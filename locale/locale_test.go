package locale

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := map[string]struct {
		want Lang
		ok   bool
	}{
		"en":    {En, true},
		"EN":    {En, true},
		"en-US": {En, true},
		"en_GB": {En, true},
		"ko":    {Default, false},
		"ko-KR": {Default, false},
		"KO":    {Default, false},
		"fr":    {Default, false},
		"":      {Default, false},
		"zh-CN": {Default, false},
		"zh-TW": {Default, false},
		"ja-JP": {Default, false},
		"es-MX": {Default, false},
	}
	for in, want := range cases {
		got, ok := Normalize(in)
		if got != want.want || ok != want.ok {
			t.Errorf("Normalize(%q) = (%q,%v), want (%q,%v)", in, got, ok, want.want, want.ok)
		}
	}
}

func TestFromRequestPrecedence(t *testing.T) {
	SetServerDefault(En)
	for _, r := range []*http.Request{
		newReq("/x?lang=ko", "en-US,en;q=0.9", "en"),
		newReq("/x", "ko-KR,ko;q=0.9,en;q=0.5", "en"),
		newReq("/x", "fr-FR,fr;q=0.9", "ko"),
		newReq("/x", "", ""),
	} {
		if got := FromRequest(r); got != En {
			t.Errorf("expected En, got %q", got)
		}
	}
}

func TestEveryShippedLanguageNegotiatesAcrossBoundaries(t *testing.T) {
	old := ServerDefault()
	defer SetServerDefault(old)
	for _, lang := range Languages() {
		t.Run(string(lang), func(t *testing.T) {
			if got, ok := Normalize(string(lang)); !ok || got != lang {
				t.Fatalf("canonical locale did not normalize: %s, %v", got, ok)
			}
			for _, r := range []*http.Request{
				newReq("/x?lang="+string(lang), "fr", "en"),
				newReq("/x", string(lang)+";q=1,en;q=0.1", "en"),
				newReq("/x", "fr", string(lang)),
			} {
				if got := FromRequest(r); got != lang {
					t.Fatalf("request locale %s, want %s", got, lang)
				}
			}
			SetServerDefault(lang)
			if FromRequest(newReq("/x", "fr", "unsupported")) != lang || FromContext(WithLang(context.Background(), lang)) != lang {
				t.Fatal("server or context preference lost")
			}
			if got, ok := FromEnv(func(key string) string {
				if key == "LATTICEOPS_LANGUAGE" {
					return string(lang)
				}
				return ""
			}); !ok || got != lang {
				t.Fatal("explicit environment preference lost")
			}
		})
	}
}

func TestAcceptLanguageQWeights(t *testing.T) {
	r := newReq("/x", "fr, en-US;q=0.8", "")
	if got := FromRequest(r); got != En {
		t.Errorf("fallback to en: got %q", got)
	}
}

func TestFromEnvPrefersLatticeOps(t *testing.T) {
	env := map[string]string{"LATTICEOPS_LANGUAGE": "en"}
	if l, ok := FromEnv(func(k string) string { return env[k] }); !ok || l != En {
		t.Errorf("LATTICEOPS_LANGUAGE should resolve to En: got %q,%v", l, ok)
	}
	env = map[string]string{"ARTEX_LANGUAGE": "en"}
	if l, ok := FromEnv(func(k string) string { return env[k] }); !ok || l != En {
		t.Errorf("legacy ARTEX_LANGUAGE honored: got %q,%v", l, ok)
	}
	if _, ok := FromEnv(func(string) string { return "" }); ok {
		t.Errorf("empty env should not resolve")
	}
	// OS LANG must be ignored
	env = map[string]string{"LANG": "ko_KR.UTF-8"}
	if _, ok := FromEnv(func(k string) string { return env[k] }); ok {
		t.Errorf("OS LANG must not be consulted")
	}
}

func TestContextRoundTrip(t *testing.T) {
	SetServerDefault(En)
	ctx := WithLang(context.Background(), En)
	if got := FromContext(ctx); got != En {
		t.Errorf("FromContext = %q", got)
	}
	if got := FromContext(context.Background()); got != En {
		t.Errorf("FromContext default = %q", got)
	}
}

func TestCatalogFallback(t *testing.T) {
	Register("test.hello", "Hello %s", "")
	if got := T(En, "test.hello", "world"); got != "Hello world" {
		t.Errorf("En lookup: %q", got)
	}
	if got := T(En, "test.missing.key"); got != "test.missing.key" {
		t.Errorf("unknown key returns key: %q", got)
	}
}

func newReq(target, acceptLang, cookie string) *http.Request {
	r, _ := http.NewRequest(http.MethodGet, "http://x"+target, nil)
	if acceptLang != "" {
		r.Header.Set("Accept-Language", acceptLang)
	}
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
	}
	return r
}

func TestRejectedLanguageWeights(t *testing.T) {
	for _, header := range []string{"en;q=0", "en;q=-1", "en;q=2", "en;q=NaN", "en;q=Inf", "en;q=broken"} {
		if got, ok := fromAcceptLanguage(header); ok {
			t.Errorf("accepted excluded/malformed language %q: %s", header, got)
		}
	}
	if got, ok := fromAcceptLanguage("ko;q=1,en;q=0.5"); !ok || got != En {
		t.Fatal("supported English fallback was not selected")
	}
}

func TestLocalizedErrorPreservesWrapping(t *testing.T) {
	cause := errors.New("user supplied literal %s")
	Register("Operation %s failed: %w", "Operation %s failed: %w", "")
	err := Errorf("Operation %s failed: %w", "raw-id", cause)
	if !errors.Is(err, cause) {
		t.Fatal("error wrapping lost")
	}
	if got := ErrorMessage(En, err); got != "Operation raw-id failed: user supplied literal %s" {
		t.Fatalf("raw cause changed: %q", got)
	}
}

func TestJoinedErrorsPreserveRawCauses(t *testing.T) {
	Register("Missing task", "Missing task", "")
	raw := errors.New("driver literal %s")
	joined := errors.Join(NewError("Missing task"), raw)
	if got := ErrorMessage(En, joined); got != "Missing task\ndriver literal %s" {
		t.Fatalf("joined localization altered raw content: %q", got)
	}
	if !errors.Is(joined, raw) {
		t.Fatal("joined cause identity lost")
	}
}
