package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestServeReturnsFatalErrorWithoutLoggingIt(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	failure := errors.New("listener failed")
	listener := failingListener{err: failure}

	err := Serve(t.Context(), logger, &http.Server{}, listener, time.Second)
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "serve HTTP") {
		t.Fatalf("Serve error = %v, want wrapped listener failure", err)
	}
	if output.Len() != 0 {
		t.Errorf("Serve logged a returned error: %s", &output)
	}
}

func TestServeLogsHTTPDiagnosticsAndShutdown(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil)).With("component", "agent")
	const failure = "test handler failed"
	server := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(failure)
	})}
	defer server.Close()

	testCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	serveCtx, stop := context.WithCancel(testCtx)
	defer stop()
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- Serve(serveCtx, logger, server, listener, 1500*time.Millisecond)
	}()

	const headerValue = "private-test-authorization"
	const bodyValue = "private-test-body"
	request, err := http.NewRequestWithContext(testCtx, http.MethodPost, "http://"+listener.Addr().String(), strings.NewReader(bodyValue))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+headerValue)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Do(request)
	if response != nil {
		response.Body.Close()
	}
	if err == nil || testCtx.Err() != nil {
		t.Fatalf("request error = %v, want the server to close the panicking connection", err)
	}
	stop()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-testCtx.Done():
		t.Fatal("timed out waiting for Serve to return")
	}

	if strings.Contains(output.String(), headerValue) || strings.Contains(output.String(), bodyValue) {
		t.Fatal("HTTP diagnostic included request credentials or body")
	}
	type logRecord struct {
		Time      time.Time `json:"time"`
		Level     string    `json:"level"`
		Message   string    `json:"msg"`
		Component string    `json:"component"`
		Subsystem string    `json:"subsystem"`
		Event     string    `json:"event"`
		TimeoutMS int64     `json:"timeout_ms"`
	}
	var records []logRecord
	decoder := json.NewDecoder(&output)
	for {
		var record logRecord
		if err := decoder.Decode(&record); err != nil {
			if err == io.EOF {
				break
			}
			t.Fatal(err)
		}
		records = append(records, record)
	}
	if len(records) != 3 {
		t.Fatalf("got %d records, want one HTTP diagnostic and two shutdown events: %+v", len(records), records)
	}
	for _, record := range records {
		if record.Component != "agent" || record.Time.IsZero() || record.Message == "" || record.Message == record.Event {
			t.Errorf("invalid common fields: %+v", record)
		}
	}
	if record := records[0]; record.Level != "ERROR" || record.Subsystem != "net/http" || !strings.Contains(record.Message, failure) {
		t.Errorf("unexpected HTTP diagnostic: %+v", record)
	}
	if record := records[1]; record.Level != "INFO" || record.Event != "server.shutdown.started" || record.TimeoutMS != 1500 {
		t.Errorf("unexpected shutdown start record: %+v", record)
	}
	if record := records[2]; record.Level != "INFO" || record.Event != "server.shutdown.completed" {
		t.Errorf("unexpected shutdown completion record: %+v", record)
	}
}

type failingListener struct{ err error }

func (listener failingListener) Accept() (net.Conn, error) { return nil, listener.err }
func (listener failingListener) Close() error              { return nil }
func (listener failingListener) Addr() net.Addr            { return &net.TCPAddr{} }
