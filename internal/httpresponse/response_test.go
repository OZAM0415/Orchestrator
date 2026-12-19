package httpresponse

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteJSONPreservesValuesAndHeaders(t *testing.T) {
	for _, tt := range []struct {
		value any
		want  string
	}{
		{nil, "null"},
		{false, "false"},
		{0, "0"},
		{"", `""`},
		{"a\n\"<&", `"a\n\"\u003c\u0026"`},
	} {
		rec := httptest.NewRecorder()
		rec.Header().Set("Cache-Control", "no-store")
		if err := WriteJSON(rec, http.StatusOK, tt.value); err != nil {
			t.Fatal(err)
		}
		resp := rec.Result()
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" ||
			resp.Header.Get("Cache-Control") != "no-store" || rec.Body.String() != tt.want+"\n" {
			t.Errorf("got %d %v %q, want %s", resp.StatusCode, resp.Header, rec.Body, tt.want)
		}
	}
}

type failingJSON struct{ cause error }

func (v failingJSON) MarshalJSON() ([]byte, error) { return nil, v.cause }

func TestWriteJSONEncodeFailureBeforeHeaders(t *testing.T) {
	cause := errors.New("private-marker")
	for _, v := range []any{make(chan int), failingJSON{cause}} {
		w := &faultWriter{header: make(http.Header)}
		err := WriteJSON(w, 200, v)
		var failure *Failure
		if !errors.As(err, &failure) || failure.Stage() != StageEncode || strings.Contains(err.Error(), "private-marker") {
			t.Fatalf("expected safe encode failure, got %v", err)
		}
		if w.headers != 0 || w.writes != 0 || len(w.header) != 0 {
			t.Error("encoding failure modified or committed headers")
		}
		if _, ok := v.(failingJSON); ok {
			var marshalErr *json.MarshalerError
			if !errors.Is(err, cause) || !errors.As(err, &marshalErr) {
				t.Error("lost encoding cause")
			}
		}
	}
}

type faultWriter struct {
	header          http.Header
	headers, writes int
	n               int
	err             error
}

func (w *faultWriter) Header() http.Header       { return w.header }
func (w *faultWriter) WriteHeader(int)           { w.headers++ }
func (w *faultWriter) Write([]byte) (int, error) { w.writes++; return w.n, w.err }

func TestWriteJSONDoesNotRetryAfterHeaders(t *testing.T) {
	cause := errors.New("private-marker")
	for _, tt := range []struct {
		name      string
		n         int
		err, want error
	}{
		{"zero", 0, cause, cause},
		{"partial", 2, cause, cause},
		{"full", len("null\n"), cause, cause},
		{"short", 2, nil, io.ErrShortWrite},
		{"no progress", 0, nil, io.ErrShortWrite},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := &faultWriter{header: make(http.Header), n: tt.n, err: tt.err}
			err := WriteJSON(w, 200, nil)
			var failure *Failure
			if !errors.As(err, &failure) || failure.Stage() != StageWrite || !errors.Is(err, tt.want) ||
				strings.Contains(err.Error(), "private-marker") || w.headers != 1 || w.writes != 1 {
				t.Errorf("err=%v, header writes=%d body writes=%d", err, w.headers, w.writes)
			}
		})
	}
}
