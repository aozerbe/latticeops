package locale

import "testing"

func TestChatShutdownTranslations(t *testing.T) {
	const key = "server is shutting down"
	if got, ok := Raw(En, key); !ok || got != key {
		t.Errorf("en: got %q, want %q", got, key)
	}
	if err := ValidateTranslations([]string{key}); err != nil {
		t.Fatal(err)
	}
}
