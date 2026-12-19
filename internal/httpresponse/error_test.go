package httpresponse

import (
	"net/http/httptest"
	"testing"
)

func TestWriteErrorKeepsChallengeAndEscapesMessage(t *testing.T) {
	w := httptest.NewRecorder()
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.Header().Set("Cache-Control", "no-store")
	if err := WriteError(w, 401, "UNAUTHORIZED", "token \"required\"\n"); err != nil {
		t.Fatal(err)
	}
	resp := w.Result()
	const want = `{"error":{"code":"UNAUTHORIZED","message":"token \"required\"\n"}}` + "\n"
	if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != "Bearer" ||
		resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("Cache-Control") != "no-store" ||
		w.Body.String() != want {
		t.Errorf("unexpected error response: %d %v %q", resp.StatusCode, resp.Header, w.Body)
	}
}
