package store

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spec-studio-app/plugin-sdk/go/plugin"
	"github.com/spec-studio-app/plugin-sdk/go/protocol"
)

// countReads counts the reads of a stream file from the disk.
func countReads(t *testing.T) *atomic.Int64 {
	t.Helper()
	var n atomic.Int64
	streamFileReads = func() { n.Add(1) }
	t.Cleanup(func() { streamFileReads = nil })
	return &n
}

func appendMany(t *testing.T, s *Store, stream string, n int) protocol.EventsAppendResult {
	t.Helper()
	evs := make([]protocol.NewEvent, n)
	for i := range evs {
		evs[i] = protocol.NewEvent{Type: "E", Data: raw(i)}
	}
	r, err := s.Append(ctx(t), protocol.EventsAppendParams{Stream: stream, Events: evs})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func length(t *testing.T, s *Store, stream string) int64 {
	t.Helper()
	n, err := s.streamLength(stream)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestStreamCacheHitDoesNotReread(t *testing.T) {
	s, _ := open(t, t.TempDir())
	appendMany(t, s, "a", 3)
	length(t, s, "a") // fills the cache
	reads := countReads(t)
	for i := 0; i < 20; i++ {
		if n := length(t, s, "a"); n != 3 {
			t.Fatalf("length %d, want 3", n)
		}
	}
	if _, err := s.Read(ctx(t), protocol.EventsReadParams{Stream: "a", After: str("1")}); err != nil {
		t.Fatal(err)
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("%d reads of the file, want 0", n)
	}
}

func TestStreamCacheSeesOwnAppendAndDelete(t *testing.T) {
	s, _ := open(t, t.TempDir())
	appendMany(t, s, "a", 2)
	if n := length(t, s, "a"); n != 2 {
		t.Fatalf("length %d", n)
	}
	appendMany(t, s, "a", 3)
	if n := length(t, s, "a"); n != 5 {
		t.Fatalf("length after append %d, want 5", n)
	}
	r, err := s.Read(ctx(t), protocol.EventsReadParams{Stream: "a", After: str("2")})
	if err != nil || len(r.Events) != 3 {
		t.Fatalf("read %+v %v", r, err)
	}
	d, err := s.DeleteStream(ctx(t), protocol.EventsDeleteParams{Stream: "a"})
	if err != nil || !d.Deleted {
		t.Fatalf("delete %+v %v", d, err)
	}
	r, err = s.Read(ctx(t), protocol.EventsReadParams{Stream: "a"})
	if err != nil || len(r.Events) != 0 {
		t.Fatalf("read after delete %+v %v", r, err)
	}
	if n := length(t, s, "a"); n != 5 {
		t.Fatalf("length after delete %d, want 5 (the count stays)", n)
	}
}

func TestStreamCacheSeesOtherStore(t *testing.T) {
	dir := t.TempDir()
	a, _ := open(t, dir)
	b, _ := open(t, dir)
	appendMany(t, a, "a", 2)
	if n := length(t, a, "a"); n != 2 {
		t.Fatalf("length %d", n)
	}
	// A wait of store a sees an append of store b, within a few polls.
	done := waitAsync(a, protocol.WatchWaitParams{Stream: "a", After: str("2"), TimeoutMs: 5000})
	time.Sleep(100 * time.Millisecond)
	appendMany(t, b, "a", 1)
	select {
	case w := <-done:
		if w.err != nil || !w.r.Changed || w.r.Cursor == nil || *w.r.Cursor != "3" {
			t.Fatalf("wait %+v %v", w.r, w.err)
		}
		if w.at > 2*PollInterval+500*time.Millisecond {
			t.Fatalf("the wait took %v", w.at)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the wait did not see the other store's append")
	}
	// A delete by store b shows to store a, and the read sees no event.
	if _, err := b.DeleteStream(ctx(t), protocol.EventsDeleteParams{Stream: "a"}); err != nil {
		t.Fatal(err)
	}
	r, err := a.Read(ctx(t), protocol.EventsReadParams{Stream: "a"})
	if err != nil || len(r.Events) != 0 {
		t.Fatalf("read after the other store's delete %+v %v", r, err)
	}
	if n := length(t, a, "a"); n != 3 {
		t.Fatalf("length %d, want 3", n)
	}
}

func TestStreamCacheCopyIsSafe(t *testing.T) {
	s, _ := open(t, t.TempDir())
	appendMany(t, s, "a", 3)
	f, err := s.loadStream("a")
	if err != nil {
		t.Fatal(err)
	}
	f.lines, f.ends, f.base = f.lines[:1], f.ends[:1], 99
	if n := length(t, s, "a"); n != 3 {
		t.Fatalf("length %d after a caller changed its copy, want 3", n)
	}
}

func TestStreamCacheIsBounded(t *testing.T) {
	c := newStreamCache()
	for i := 0; i < streamCacheEntries*2; i++ {
		c.put(string(rune('a'+i%26))+string(rune('a'+i/26)), fileID{size: 1}, &streamFile{size: 1})
	}
	if c.order.Len() != streamCacheEntries || len(c.items) != streamCacheEntries {
		t.Fatalf("%d entries, want %d", c.order.Len(), streamCacheEntries)
	}
	c.put("big", fileID{}, &streamFile{size: streamCacheBytes + 1})
	if c.get("big", fileID{}) != nil {
		t.Fatal("a file over the limit was kept")
	}
}

func BenchmarkStreamLength(b *testing.B) {
	s := New()
	if err := s.Open(context.Background(), plugin.OpenOptions{
		Settings: map[string]string{SettingDataDir: b.TempDir()},
		Host:     protocol.Host{Kind: "relay", Version: "0.6.0"},
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.Close(context.Background()) })
	evs := make([]protocol.NewEvent, 5000)
	for i := range evs {
		evs[i] = protocol.NewEvent{Type: "E", Data: json.RawMessage(`{"n":1,"text":"some event text for the stream"}`)}
	}
	if _, err := s.Append(context.Background(), protocol.EventsAppendParams{Stream: "bench", Events: evs}); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if n, err := s.streamLength("bench"); err != nil || n != 5000 {
			b.Fatal(n, err)
		}
	}
}
