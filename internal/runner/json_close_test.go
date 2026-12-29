package runner

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

type trackedBody struct {
	io.Reader
	closed bool
}

func (b *trackedBody) Close() error { b.closed = true; return nil }

// With -json the API response body is handed to the runner, which is the only
// place that can close it. Leaving it open leaks a connection per domain when
// a list is processed.
func TestWriteJSONLineClosesBody(t *testing.T) {
	body := &trackedBody{Reader: strings.NewReader(`{"domain":"example.com"}`)}
	buf := &bytes.Buffer{}
	if err := writeJSONLine(buf, body); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "{\"domain\":\"example.com\"}\n" {
		t.Fatalf("output = %q", buf.String())
	}
	if !body.closed {
		t.Fatal("response body was not closed")
	}
}
