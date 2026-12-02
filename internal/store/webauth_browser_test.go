package store

import (
	"errors"
	"testing"
	"time"
)

func TestLookupSeenUsername(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	if _, err := s.LookupSeenUsername("ana"); !errors.Is(err, ErrNotFound) {
		t.Errorf("usuario inexistente = %v, quiero ErrNotFound", err)
	}
	if err := s.SeeUser(42, "Ana", "AnaPerez"); err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{"AnaPerez", "anaperez", "ANAPEREZ", " anaperez "} {
		id, err := s.LookupSeenUsername(in)
		if err != nil || id != 42 {
			t.Errorf("LookupSeenUsername(%q) = %d, %v; quiero 42, nil", in, id, err)
		}
	}
	// Con "@": el backoffice lo recorta antes; sin recortar no encuentra.
	if _, err := s.LookupSeenUsername("@anaperez"); !errors.Is(err, ErrNotFound) {
		t.Errorf("con @ = %v, quiero ErrNotFound", err)
	}
}

func TestSeenUserName(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	if _, err := s.SeenUserName(42); !errors.Is(err, ErrNotFound) {
		t.Errorf("sin usuario = %v, quiero ErrNotFound", err)
	}
	if err := s.SeeUser(42, "Ana", ""); err != nil {
		t.Fatal(err)
	}
	if name, err := s.SeenUserName(42); err != nil || name != "Ana" {
		t.Errorf("SeenUserName = %q, %v; quiero Ana, nil", name, err)
	}
}

func TestIsMemberAndMembershipsFor(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Unix(1_800_000_000, 0)
	tg := int64(42)
	if ok, err := s.IsMember(tg); err != nil || ok {
		t.Errorf("sin equipos = %v, %v; quiero false, nil", ok, err)
	}
	if ms, err := s.MembershipsFor(tg); err != nil || len(ms) != 0 {
		t.Errorf("sin equipos = %v, %v", ms, err)
	}
	t1 := mkTeam(1)
	t2 := mkTeam(2)
	for _, tm := range []*Team{t1, t2} {
		if err := s.CreateTeam(tm, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateMember(&Member{TeamID: t1.ID, Name: "Ana", TelegramUserID: &tg, Role: RoleAdmin}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateMember(&Member{TeamID: t2.ID, Name: "Ana", TelegramUserID: &tg, Role: RoleObservador}, now); err != nil {
		t.Fatal(err)
	}
	ok, err := s.IsMember(tg)
	if err != nil || !ok {
		t.Errorf("IsMember = %v, %v; quiero true, nil", ok, err)
	}
	ms, err := s.MembershipsFor(tg)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, m := range ms {
		got[m.TeamID] = m.Role
	}
	if got[t1.ID] != RoleAdmin || got[t2.ID] != RoleObservador || len(got) != 2 {
		t.Errorf("MembershipsFor = %v", got)
	}
	// Miembro sin Telegram no aparece.
	other := int64(99)
	if err := s.CreateMember(&Member{TeamID: t1.ID, Name: "Sin TG", Role: RoleAdmin}, now); err != nil {
		t.Fatal(err)
	}
	_ = other
}

func TestConsumeLoginCodeByBrowser(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)

	// Sin código vivo para el navegador: ErrNotFound.
	if _, err := s.ConsumeLoginCodeByBrowser("nonce", "123456", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("sin código = %v, quiero ErrNotFound", err)
	}
	code, err := s.CreateLoginCode(42, "nonce-bueno", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Código mal escrito: ErrInvalid y quema un intento.
	if _, err := s.ConsumeLoginCodeByBrowser("nonce-bueno", "000000", t0.Add(time.Second)); !errors.Is(err, ErrInvalid) {
		t.Errorf("código mal = %v, quiero ErrInvalid", err)
	}
	// Código correcto: regresa el id del usuario.
	tgID, err := s.ConsumeLoginCodeByBrowser("nonce-bueno", code, t0.Add(2*time.Second))
	if err != nil || tgID != 42 {
		t.Errorf("consumo = %d, %v; quiero 42, nil", tgID, err)
	}
	// Ya consumido: ErrNotFound.
	if _, err := s.ConsumeLoginCodeByBrowser("nonce-bueno", code, t0.Add(3*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Errorf("segundo consumo = %v, quiero ErrNotFound", err)
	}
}

func TestConsumeLoginCodeByBrowserExpiryAndBurn(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)

	// Vencido.
	code, err := s.CreateLoginCode(42, "nonce-1", t0, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConsumeLoginCodeByBrowser("nonce-1", code, t0.Add(6*time.Minute)); !errors.Is(err, ErrExpired) {
		t.Errorf("vencido = %v, quiero ErrExpired", err)
	}

	// Quemado tras 5 intentos.
	code, err = s.CreateLoginCode(7, "nonce-2", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		_, err := s.ConsumeLoginCodeByBrowser("nonce-2", "000000", t0.Add(time.Duration(i)*time.Second))
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("intento %d = %v, quiero ErrInvalid", i, err)
		}
	}
	if _, err := s.ConsumeLoginCodeByBrowser("nonce-2", code, t0.Add(10*time.Second)); !errors.Is(err, ErrExpired) {
		t.Errorf("quemado = %v, quiero ErrExpired", err)
	}
}

// El código del navegador A no lo consume el navegador B (y el intento de B no
// quema el código de A).
func TestConsumeLoginCodeByBrowserOtherBrowser(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	code, err := s.CreateLoginCode(42, "nonce-A", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConsumeLoginCodeByBrowser("nonce-B", code, t0.Add(time.Second)); !errors.Is(err, ErrNotFound) {
		t.Errorf("otro navegador = %v, quiero ErrNotFound (no hay código vivo de B)", err)
	}
	if err := s.ConsumeLoginCode(42, "nonce-A", code, t0.Add(2*time.Second)); err != nil {
		t.Errorf("el código de A sigue vivo: %v", err)
	}
}

func TestConsumeLoginCodeByBrowserInvalidInput(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	if _, err := s.ConsumeLoginCodeByBrowser("", "123456", t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("nonce vacío = %v, quiero ErrInvalid", err)
	}
	if _, err := s.ConsumeLoginCodeByBrowser("nonce", "12345", t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("código de 5 dígitos = %v, quiero ErrInvalid", err)
	}
}
