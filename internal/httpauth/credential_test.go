package httpauth

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadTokenFile(t *testing.T) {
	token := "sample-marker"
	const limit = 16 * 1024
	path := filepath.Join(t.TempDir(), "private-marker")
	for _, tt := range []struct {
		name, content, want string
	}{
		{"plain", token, token},
		{"line feed", token + "\n", token},
		{"Windows line ending", token + "\r\n", token},
		{"maximum", strings.Repeat("x", limit), strings.Repeat("x", limit)},
		{"over limit including newline", strings.Repeat("x", limit) + "\n", ""},
		{"empty", "", ""},
		{"newline only", "\n", ""},
		{"space", " " + token, ""},
		{"tab", token + "\t", ""},
		{"invalid syntax", token + ",", ""},
		{"carriage return", token + "\r", ""},
		{"multiple lines", token + "\n" + token, ""},
		{"extra ending", token + "\n\n", ""},
		{"mixed endings", token + "\n\r\n", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tt.content), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := ReadTokenFile(path)
			if got != tt.want || (err != nil) != (tt.want == "") {
				t.Fatal("unexpected file credential result")
			}
			if err != nil && strings.Contains(err.Error(), "marker") {
				t.Fatal("token file error exposed credentials or path")
			}
		})
	}
}

func TestRejectUnsafeTokenPath(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "private-marker")
	for _, path := range []string{"", "private-marker", dir, missing} {
		value, err := ReadTokenFile(path)
		if err == nil || value != "" || strings.Contains(err.Error(), "marker") || strings.Contains(err.Error(), dir) {
			t.Fatal("expected a safe path error")
		}
		if path == missing && !errors.Is(err, os.ErrNotExist) {
			t.Fatal("missing underlying filesystem cause")
		}
	}
}

func TestRejectSymlinkToken(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "token")
	link := filepath.Join(dir, "private-marker")
	if err := os.WriteFile(target, []byte("sample-marker"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create symbolic link: %v", err)
	}
	if token, err := ReadTokenFile(link); err == nil || token != "" || strings.Contains(err.Error(), "marker") {
		t.Fatal("expected rejection without path disclosure")
	}
}
