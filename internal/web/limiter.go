// Límite por IP en memoria: ventana deslizante simple con mapa + mutex. Es
// una barrera anti fuerza bruta sobre el límite de la base (un código por
// usuario por minuto): si se reinicia el proceso se pierde, no pasa nada.
package web

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

const ipMapPurgeEvery = 4096

var randRead = rand.Read

// ipLimiter permite a lo sumo max eventos por ventana deslizante de window.
type ipLimiter struct {
	mu     sync.Mutex
	hits   map[string][]time.Time
	window time.Duration
	max    int
	now    func() time.Time
}

func newIPLimiter(max int, window time.Duration, now func() time.Time) *ipLimiter {
	return &ipLimiter{hits: map[string][]time.Time{}, window: window, max: max, now: now}
}

// allow registra un intento de ip y dice si pasa el límite.
func (l *ipLimiter) allow(ip string) bool {
	now := l.now().UTC()
	cut := now.Add(-l.window)
	l.mu.Lock()
	defer l.mu.Unlock()
	keep := l.hits[ip][:0]
	for _, t := range l.hits[ip] {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	if len(keep) >= l.max {
		l.hits[ip] = keep
		return false
	}
	l.hits[ip] = append(keep, now)
	if len(l.hits) > ipMapPurgeEvery {
		l.purgeLocked(cut)
	}
	return true
}

// cleanup borra las entradas viejas de todas las IPs (purga periódica).
func (l *ipLimiter) cleanup() {
	cut := l.now().UTC().Add(-l.window)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.purgeLocked(cut)
}

func (l *ipLimiter) purgeLocked(cut time.Time) {
	for ip, hits := range l.hits {
		keep := hits[:0]
		for _, t := range hits {
			if t.After(cut) {
				keep = append(keep, t)
			}
		}
		if len(keep) == 0 {
			delete(l.hits, ip)
		} else {
			l.hits[ip] = keep
		}
	}
}

// nonceCookie genera el valor de la cookie atc_login: 32 bytes aleatorios.
// Solo el hash viaja a la base; el navegador lo guarda en la cookie HttpOnly,
// así que nadie puede ligar su código a otro navegador.
func nonceCookie() (string, error) {
	b := make([]byte, 32)
	if _, err := randRead(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// validNonce acepta solo nonces con la forma que genera nonceCookie (32 bytes
// en base64url): un valor arbitrario en la cookie no se reusa.
func validNonce(v string) bool {
	if len(v) != 43 {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
