package web

import "testing"

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{
		"/skus/3":              "/skus/3",
		"/catalog?page=2":      "/catalog?page=2",
		"":                     "/catalog",
		"https://evil.example": "/catalog",
		"//evil.example":       "/catalog",
		"/\\evil.example":      "/catalog",
		"javascript:alert(1)":  "/catalog",
		"/\t/evil.example":     "/catalog",
		"/\n/evil.example":     "/catalog",
		"/ /evil.example":      "/catalog",
		"/a\\b":                "/catalog",
		"/suppliers/2?page=3":  "/suppliers/2?page=3",
	} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}
