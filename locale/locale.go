// Package locale provides LatticeOps's English-only interface language helpers.
package locale

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
)

// Lang is a supported interface language code.
type Lang string

const (
	// En is English, the only supported product language.
	En Lang = "en"
)

// Default is the fallback language.
const Default = En

// CookieName is the browser cookie historically used to persist locale.
const CookieName = "latticeops_locale"

// QueryParam is the URL query key used on SSE streams and download links.
const QueryParam = "lang"

// Supported reports whether l is a supported language ("en").
func Supported(l Lang) bool {
	return l == En
}

// Normalize accepts English language tags ("en", "en-US", "en_GB", "en;...")
// and returns (En, true). Non-English or empty tags return (Default, false).
func Normalize(s string) (Lang, bool) {
	s = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "_", "-")
	if s == "" {
		return Default, false
	}
	primary := s
	if i := strings.IndexAny(primary, "-;"); i >= 0 {
		primary = primary[:i]
	}
	if primary == string(En) {
		return En, true
	}
	return Default, false
}

// matchDefinitions keeps definition-driven matching available for unit tests.
func matchDefinitions(s string, parts []string, defs []Definition) (Lang, bool) {
	exact := func(token string) (Lang, bool) {
		for _, d := range defs {
			if strings.ToLower(string(d.ID)) == token {
				return d.ID, true
			}
			for _, alias := range d.Aliases {
				if strings.ToLower(alias) == token {
					return d.ID, true
				}
			}
		}
		return Default, false
	}
	if lang, ok := exact(s); ok {
		return lang, true
	}
	for n := len(parts) - 1; n >= 1; n-- {
		if lang, ok := exact(strings.Join(parts[:n], "-")); ok {
			return lang, true
		}
	}
	return Default, false
}

var serverDefault atomic.Value // stores Lang

// SetServerDefault records the server-wide default language (always coerced to En).
func SetServerDefault(l Lang) {
	if !Supported(l) {
		l = Default
	}
	serverDefault.Store(l)
}

// ServerDefault returns the configured server-wide default language (En).
func ServerDefault() Lang {
	if v, ok := serverDefault.Load().(Lang); ok && Supported(v) {
		return v
	}
	return Default
}

// FromEnv resolves a server default from LATTICEOPS_LANGUAGE / SCOPEWEAVER_LANGUAGE / ARTEX_LANGUAGE.
func FromEnv(getenv func(string) string) (Lang, bool) {
	for _, key := range []string{"LATTICEOPS_LANGUAGE", "SCOPEWEAVER_LANGUAGE", "ARTEX_LANGUAGE"} {
		if raw := getenv(key); strings.TrimSpace(raw) != "" {
			if l, ok := Normalize(raw); ok {
				return l, true
			}
		}
	}
	return Default, false
}

type ctxKey struct{}

// WithLang returns a copy of ctx carrying the negotiated request language.
func WithLang(ctx context.Context, l Lang) context.Context {
	if !Supported(l) {
		l = Default
	}
	return context.WithValue(ctx, ctxKey{}, l)
}

// FromContext returns the language stored by WithLang, or Default.
func FromContext(ctx context.Context) Lang {
	if ctx != nil {
		if l, ok := ctx.Value(ctxKey{}).(Lang); ok && Supported(l) {
			return l
		}
	}
	return ServerDefault()
}

// FromRequest negotiates the language for an HTTP request, always resolving to En.
func FromRequest(r *http.Request) Lang {
	if r == nil {
		return ServerDefault()
	}
	if raw := r.URL.Query().Get(QueryParam); raw != "" {
		if l, ok := Normalize(raw); ok {
			return l
		}
	}
	if l, ok := fromAcceptLanguage(r.Header.Get("Accept-Language")); ok {
		return l
	}
	if c, err := r.Cookie(CookieName); err == nil {
		if l, ok := Normalize(c.Value); ok {
			return l
		}
	}
	return ServerDefault()
}

func fromAcceptLanguage(header string) (Lang, bool) {
	if strings.TrimSpace(header) == "" {
		return Default, false
	}
	bestLang := Default
	bestQ := -1.0
	found := false
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		tag := part
		q := 1.0
		if semi := strings.Index(part, ";"); semi >= 0 {
			tag = strings.TrimSpace(part[:semi])
			q = parseQ(part[semi+1:])
		}
		l, ok := Normalize(tag)
		if !ok || q <= 0 || q > 1 {
			continue
		}
		if q > bestQ {
			bestQ, bestLang, found = q, l, true
		}
	}
	return bestLang, found
}

func parseQ(seg string) float64 {
	seg = strings.TrimSpace(seg)
	if !strings.HasPrefix(seg, "q=") {
		return 1.0
	}
	q, err := strconv.ParseFloat(strings.TrimSpace(seg[2:]), 64)
	if err != nil || math.IsNaN(q) || math.IsInf(q, 0) || q < 0 || q > 1 {
		return 0
	}
	return q
}

// Resolve uses the configured default for an omitted language.
func Resolve(l Lang) Lang {
	if Supported(l) {
		return l
	}
	return ServerDefault()
}

// First supports optional language arguments.
func First(langs []Lang) Lang {
	if len(langs) > 0 {
		return Resolve(langs[0])
	}
	return ServerDefault()
}

// Explicit reports a language attached to a run/request, without applying defaults.
func Explicit(ctx context.Context) (Lang, bool) {
	if ctx != nil {
		if lang, ok := ctx.Value(ctxKey{}).(Lang); ok && Supported(lang) {
			return lang, true
		}
	}
	return Default, false
}
