package ask

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"atc/internal/store"
	"atc/internal/telegram"
)

// Modos del poller.
const (
	ModeOnDemand = "on-demand" // solo escucha mientras hay preguntas pendientes
	ModeAlways   = "always"    // escucha siempre
	ModeOff      = "off"       // nunca escucha (las preguntas no podrán responderse)
)

type Getter interface {
	GetUpdates(ctx context.Context, offset int, wait time.Duration) ([]telegram.Update, error)
}

type PollerConfig struct {
	Mode     string
	Wait     time.Duration // cuánto retiene Telegram cada petición (long poll, máx. 50 s)
	Interval time.Duration // pausa extra entre peticiones
}

// Poller lee updates de Telegram con long polling. Telegram retiene cada petición
// hasta Wait o hasta que llega algo, así que en reposo es ~1 petición cada Wait.
// En modo on-demand no hace ninguna petición si no hay preguntas pendientes.
type Poller struct {
	tg      Getter
	st      *store.Store
	handle  func(context.Context, telegram.Update)
	pending func() bool
	cfg     PollerConfig
	log     *slog.Logger
	wake    chan struct{}
	sleep   func(context.Context, time.Duration) error

	mu          sync.Mutex
	listenUntil time.Time
	active      bool
	lastOK      time.Time
	lastErr     string
	requests    int64
}

func NewPoller(tg Getter, st *store.Store, handle func(context.Context, telegram.Update), pending func() bool,
	cfg PollerConfig, log *slog.Logger) *Poller {
	if cfg.Mode == "" {
		cfg.Mode = ModeOnDemand
	}
	return &Poller{tg: tg, st: st, handle: handle, pending: pending, cfg: cfg, log: log,
		wake: make(chan struct{}, 1), sleep: sleepCtx}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Wake despierta al poller (nueva pregunta).
func (p *Poller) Wake() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Listen fuerza a escuchar durante d aunque no haya preguntas (para whoami).
func (p *Poller) Listen(d time.Duration) {
	p.mu.Lock()
	if u := time.Now().Add(d); u.After(p.listenUntil) {
		p.listenUntil = u
	}
	p.mu.Unlock()
	p.Wake()
}

func (p *Poller) shouldPoll() bool {
	switch p.cfg.Mode {
	case ModeOff:
		return false
	case ModeAlways:
		return true
	}
	p.mu.Lock()
	listening := time.Now().Before(p.listenUntil)
	p.mu.Unlock()
	return listening || p.pending()
}

type Status struct {
	Mode     string    `json:"mode"`
	Active   bool      `json:"active"`
	WaitSec  int       `json:"wait_seconds"`
	Requests int64     `json:"requests"`
	LastOK   time.Time `json:"last_ok,omitzero"`
	LastErr  string    `json:"last_error,omitempty"`
}

func (p *Poller) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Status{Mode: p.cfg.Mode, Active: p.active, WaitSec: int(p.cfg.Wait / time.Second),
		Requests: p.requests, LastOK: p.lastOK, LastErr: p.lastErr}
}

func (p *Poller) setActive(a bool) {
	p.mu.Lock()
	changed := p.active != a
	p.active = a
	p.mu.Unlock()
	if changed {
		p.log.Info("poller", "active", a, "mode", p.cfg.Mode)
	}
}

// Run corre hasta que ctx termine.
func (p *Poller) Run(ctx context.Context) {
	if p.cfg.Mode == ModeOff {
		p.log.Warn("poller apagado (POLL_MODE=off): las preguntas no podrán responderse")
		return
	}
	backoff := time.Duration(0)
	for ctx.Err() == nil {
		if !p.shouldPoll() {
			p.setActive(false)
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
			case <-time.After(30 * time.Second): // por si una pregunta se creó sin Wake
			}
			continue
		}
		p.setActive(true)

		off, err := p.st.UpdateOffset()
		if err != nil {
			p.fail(err)
			_ = p.sleep(ctx, 5*time.Second)
			continue
		}
		p.mu.Lock()
		p.requests++
		p.mu.Unlock()
		ups, err := p.tg.GetUpdates(ctx, off, p.cfg.Wait)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			p.fail(err)
			backoff = nextBackoff(backoff, err)
			_ = p.sleep(ctx, backoff)
			continue
		}
		backoff = 0
		p.mu.Lock()
		p.lastOK, p.lastErr = time.Now(), ""
		p.mu.Unlock()

		for _, u := range ups {
			p.handle(ctx, u)
			// Confirmamos a Telegram (vía offset) solo lo ya procesado y guardado.
			if err := p.st.SetUpdateOffset(u.UpdateID + 1); err != nil {
				p.fail(err)
			}
		}
		if p.cfg.Interval > 0 {
			_ = p.sleep(ctx, p.cfg.Interval)
		}
	}
}

func (p *Poller) fail(err error) {
	p.mu.Lock()
	p.lastErr = err.Error()
	p.mu.Unlock()
	p.log.Warn("poller", "error", err.Error())
}

func nextBackoff(cur time.Duration, err error) time.Duration {
	var ae *telegram.APIError
	if errors.As(err, &ae) && ae.Code == 409 {
		// Otro proceso hace getUpdates o hay webhook configurado.
		return 30 * time.Second
	}
	if errors.As(err, &ae) && ae.Code == 429 && ae.RetryAfter > 0 {
		return time.Duration(ae.RetryAfter) * time.Second
	}
	if cur == 0 {
		return 2 * time.Second
	}
	return min(cur*2, 60*time.Second)
}
