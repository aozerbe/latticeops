package server

import (
	"encoding/json"
	"github.com/aozerbe/latticeops/locale"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLocaleMiddlewareErrorAndSSE(t *testing.T) {
	h := withLocale(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if locale.FromContext(r.Context()) != locale.En {
			t.Error("request language missing")
		}
		if _, ok := w.(http.Flusher); !ok {
			t.Error("SSE flushing unavailable")
		}
		writeErr(w, 400, "language must be en")
	}))
	r := httptest.NewRequest("GET", "/api/settings?lang=ko", nil)
	r.Header.Set("Accept-Language", "en")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "language must be en") || w.Header().Get("Content-Language") != "en" {
		t.Fatalf("bad response: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(strings.Join(w.Header().Values("Vary"), ","), "Cookie") {
		t.Fatal("cookie language missing cache variation")
	}
}

func TestLocaleMiddlewarePreservesUnknownUserError(t *testing.T) {
	w := httptest.NewRecorder()
	lw := &localeWriter{w, locale.En}
	writeErr(lw, 400, "user supplied raw error")
	if !strings.Contains(w.Body.String(), "user supplied raw error") {
		t.Fatal("unknown content changed")
	}
}

func TestDynamicErrorPreservesRawArguments(t *testing.T) {
	const template = "Asset %s is outside the authorized scope (task %d)"
	locale.Register(template, template, "")
	raw := "raw-asset/%s?q=<raw>"
	err := locale.Errorf(template, raw, 17)
	h := withLocale(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeError(w, 400, err) }))
	r := httptest.NewRequest("GET", "/api/test", nil)
	r.Header.Set("Accept-Language", "ko")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var response struct {
		Error string `json:"error"`
	}
	if decodeErr := json.Unmarshal(w.Body.Bytes(), &response); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if response.Error != "Asset "+raw+" is outside the authorized scope (task 17)" {
		t.Fatalf("wrong error or modified raw argument: %q", response.Error)
	}
	if err.Error() != "Asset "+raw+" is outside the authorized scope (task 17)" {
		t.Fatal("error identity changed")
	}
}

func TestUpdateProgressRendersCleanly(t *testing.T) {
	p := updateProgress{message: locale.M("Downloading %s (%s)…", "raw.zip", "12 MB"), cause: locale.Errorf("Release package does not contain %s", "raw.exe")}
	en := p.inLanguage(locale.En)
	if en.Message != "Downloading raw.zip (12 MB)…" {
		t.Fatalf("progress message mismatch: %q", en.Message)
	}
	if !strings.Contains(en.Error, "Release package does not contain") || !strings.Contains(en.Error, "raw.exe") {
		t.Fatalf("error raw argument mismatch: %q", en.Error)
	}
	if p.Message != "" || p.Error != "" {
		t.Fatal("subscriber mutated shared event")
	}
}

func TestAllProductionPackagesHaveEnglishTranslations(t *testing.T) {
	keys := locale.Keys()
	var production []string
	for _, key := range keys {
		if key == "Asset %s is outside the authorized scope (task %d)" {
			continue
		}
		production = append(production, key)
	}
	if len(production) < 2000 {
		t.Fatalf("production key count unexpectedly small: %d", len(production))
	}
	if err := locale.ValidateTextTranslations(production); err != nil {
		t.Fatal(err)
	}
	if err := locale.ValidateTextTranslations([]string{reporterToolCallMessage}); err != nil {
		t.Fatal(err)
	}
	trigger, _ := locale.Raw(locale.En, reporterToolCallMessage)
	if reporterTriggerText(trigger, locale.En) != reporterToolCallMessage {
		t.Fatal("stock reporter trigger not preserved")
	}
	if reporterTriggerText(trigger+" user edit", locale.En) != trigger+" user edit" {
		t.Fatal("edited trigger changed")
	}
	if !isDefaultConversationTitle(locale.Text(locale.En, "New conversation")) {
		t.Fatal("stock conversation title not recognized")
	}
}

func TestLocaleMiddlewareFallsBackToEnglish(t *testing.T) {
	old := locale.ServerDefault()
	locale.SetServerDefault(locale.En)
	defer locale.SetServerDefault(old)
	h := withLocale(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, 400, locale.NewError("language must be en"))
	}))
	for _, tc := range []struct{ query, header, cookie string }{
		{"zh-Hans", "ko", "en"},
		{"", "zh-Hant;q=1,zh-CN;q=0.7,ko;q=0.2", "en"},
		{"ja-JP", "es", "ko"},
		{"unsupported", "fr", "unsupported"},
	} {
		r := httptest.NewRequest("GET", "/api/settings?lang="+tc.query, nil)
		r.Header.Set("Accept-Language", tc.header)
		r.AddCookie(&http.Cookie{Name: locale.CookieName, Value: tc.cookie})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Header().Get("Content-Language") != "en" {
			t.Fatalf("wrong negotiated language: %s", w.Header().Get("Content-Language"))
		}
		if !strings.Contains(w.Body.String(), "language must be en") {
			t.Fatalf("unexpected error body: %s", w.Body)
		}
	}
}
