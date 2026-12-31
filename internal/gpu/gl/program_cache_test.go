package gl

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/internal/gpu"
)

func TestProgramDiskCacheRoundTripAndKeying(t *testing.T) {
	dir := t.TempDir()
	c := newProgramDiskCache(dir, "VendorA", "RendererA", "OpenGL ES 3.2")
	key1 := c.key("vs1", "fs1")
	key2 := c.key("vs1", "fs2")
	keyOther := newProgramDiskCache(dir, "VendorB", "RendererA", "OpenGL ES 3.2").key("vs1", "fs1")
	if key1 == key2 || key1 == keyOther {
		t.Fatalf("expected distinct keys, got %q %q %q", key1, key2, keyOther)
	}

	payload := []byte("compiled-binary-bytes-12345")
	c.writeSync(key1, 0x8888, payload)

	// Fresh cache instance loads from disk without warm memory map.
	c2 := newProgramDiskCache(dir, "VendorA", "RendererA", "OpenGL ES 3.2")
	got, ok := c2.get(key1)
	if !ok {
		t.Fatal("expected cache hit from disk")
	}
	if got.format != 0x8888 || !bytes.Equal(got.data, payload) {
		t.Fatalf("unexpected cached binary: format=%#x data=%q", got.format, got.data)
	}
}

func TestProgramDiskCacheRejectsCorruption(t *testing.T) {
	dir := t.TempDir()
	c := newProgramDiskCache(dir, "V", "R", "3.2")
	key := c.key("vs", "fs")
	c.writeSync(key, 42, []byte("good-payload"))

	p := c.path(key)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 0xff
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, ok := c.get(key); ok {
		t.Fatal("expected corrupt entry to be rejected")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("expected corrupt file to be deleted, stat err=%v", err)
	}
}

func TestProgramDiskCachePrune(t *testing.T) {
	dir := t.TempDir()
	c := newProgramDiskCache(dir, "V", "R", "3.2")
	base := time.Now().Add(-time.Hour)
	for i := range 5 {
		k := c.key("v", string(rune('a'+i)))
		c.writeSync(k, 1, bytes.Repeat([]byte{byte(i + 1)}, 100))
		ts := base.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(c.path(k), ts, ts)
	}
	c.prune(3, 1<<20)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".bin" {
			count++
		}
	}
	if count != 3 {
		t.Fatalf("expected 3 remaining files after prune, got %d", count)
	}
	if _, err := os.Stat(c.path(c.key("v", "a"))); !os.IsNotExist(err) {
		t.Fatal("expected oldest entry to be evicted")
	}
	if _, err := os.Stat(c.path(c.key("v", "e"))); err != nil {
		t.Fatalf("expected newest entry to remain: %v", err)
	}
}

func TestDefaultGeneralClassesFor(t *testing.T) {
	wantAndroid := uint32(1<<gpu.ClassGlyph | 1<<gpu.ClassSubpixel)
	if got := defaultGeneralClassesFor("android"); got != wantAndroid {
		t.Fatalf("android: got %#x, want %#x", got, wantAndroid)
	}
	for _, goos := range []string{"linux", "js"} {
		if got := defaultGeneralClassesFor(goos); got != 0 {
			t.Fatalf("%s: got %#x, want 0", goos, got)
		}
	}
}
