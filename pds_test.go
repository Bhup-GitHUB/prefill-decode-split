package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBreakEven(t *testing.T) {
	if got := breakEvenTokens(86, 5, 0.5); got != 20 {
		t.Fatalf("got %d tokens, want 20", got)
	}
}

func TestCacheSize(t *testing.T) {
	if got := cacheBytesPerToken(32, 8, 128, 2); got != 131072 {
		t.Fatalf("got %d bytes, want 131072", got)
	}
}

func TestLinkSpeed(t *testing.T) {
	started := time.Now()
	if _, err := copyLimited(io.Discard, bytes.NewReader(make([]byte, 50_000_000)), 1); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took < 360*time.Millisecond || took > 440*time.Millisecond {
		t.Fatalf("50 MB at 1 Gb/s took %s, want about 400ms", took)
	}
}

func TestMoveKeepsBytes(t *testing.T) {
	data := make([]byte, 3_000_001)
	rand.New(rand.NewSource(1)).Read(data)
	from := filepath.Join(t.TempDir(), "from")
	to := filepath.Join(t.TempDir(), "to")
	if err := os.WriteFile(from, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := move(from, to, 0); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(to)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(data) {
		t.Fatal("the file changed on the way")
	}
}

func TestRereadFailsTheRun(t *testing.T) {
	for _, test := range []struct {
		reread int
		fails  bool
	}{{1, false}, {1000, true}} {
		dir := t.TempDir()
		for _, name := range []string{"reader", "writer"} {
			if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "reader", cacheFile), []byte("cache"), 0o644); err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/completion" {
				fmt.Fprint(w, "{}")
				return
			}
			fmt.Fprint(w, "data: {\"content\":\"hi\",\"stop\":false}\n\n")
			fmt.Fprintf(w, "data: {\"stop\":true,\"timings\":{\"prompt_n\":%d}}\n\n", test.reread)
		}))
		_, err := handOver(context.Background(), client{"writer", server.URL}, dir, make([]int, 1000), 0, steps{})
		server.Close()
		if test.fails && (err == nil || !strings.Contains(err.Error(), "handover did not work")) {
			t.Fatalf("reread of %d tokens gave %v", test.reread, err)
		}
		if !test.fails && err != nil {
			t.Fatal(err)
		}
	}
}
