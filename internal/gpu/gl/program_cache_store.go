package gl

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/egoist/mygo/internal/gpu"
)

const (
	progCacheMagic    = "MGPB"
	progCacheVersion  = uint32(1)
	progCacheHeaderSz = 20 // magic(4) + version(4) + format(4) + payloadLen(4) + crc32(4)
	progCacheMaxFiles = 96
	progCacheMaxBytes = 24 << 20
	progCacheMaxEntry = 8 << 20
	progCacheQueueCap = 32
)

type cachedProgramBinary struct {
	format uint32
	data   []byte
}

type programWriteReq struct {
	key    string
	format uint32
	data   []byte
}

// programDiskCache caches compiled GLES3 program binaries in memory and on
// disk, keyed by GPU vendor, renderer, GL version, and shader sources.
type programDiskCache struct {
	dir    string
	vendor string
	render string
	ver    string
	mem    sync.Map // string -> cachedProgramBinary

	writeOnce sync.Once
	writeCh   chan programWriteReq
}

func defaultProgramCacheDir() string {
	if os.Getenv("MYGO_SHADER_CACHE") == "0" {
		return ""
	}
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		var err error
		base, err = os.UserCacheDir()
		if err != nil || base == "" {
			return ""
		}
	}
	return filepath.Join(base, "mygo-gl-programs")
}

func newProgramDiskCache(dir, vendor, renderer, version string) *programDiskCache {
	if dir == "" {
		return nil
	}
	return &programDiskCache{
		dir:    dir,
		vendor: vendor,
		render: renderer,
		ver:    version,
	}
}

func (c *programDiskCache) key(vertex, fragment string) string {
	h := sha256.New()
	writePart := func(s string) {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	writePart(c.vendor)
	writePart(c.render)
	writePart(c.ver)
	writePart(vertex)
	h.Write([]byte(fragment))
	return hex.EncodeToString(h.Sum(nil))
}

func (c *programDiskCache) path(key string) string {
	return filepath.Join(c.dir, key+".bin")
}

func encodeProgramBinary(format uint32, data []byte) []byte {
	out := make([]byte, progCacheHeaderSz+len(data))
	copy(out[0:4], progCacheMagic)
	binary.LittleEndian.PutUint32(out[4:8], progCacheVersion)
	binary.LittleEndian.PutUint32(out[8:12], format)
	binary.LittleEndian.PutUint32(out[12:16], uint32(len(data)))
	binary.LittleEndian.PutUint32(out[16:20], crc32.ChecksumIEEE(data))
	copy(out[progCacheHeaderSz:], data)
	return out
}

func decodeProgramBinary(raw []byte) (cachedProgramBinary, bool) {
	if len(raw) <= progCacheHeaderSz || string(raw[0:4]) != progCacheMagic {
		return cachedProgramBinary{}, false
	}
	if binary.LittleEndian.Uint32(raw[4:8]) != progCacheVersion {
		return cachedProgramBinary{}, false
	}
	format := binary.LittleEndian.Uint32(raw[8:12])
	n := binary.LittleEndian.Uint32(raw[12:16])
	wantCRC := binary.LittleEndian.Uint32(raw[16:20])
	if n == 0 || n > progCacheMaxEntry || progCacheHeaderSz+int(n) != len(raw) {
		return cachedProgramBinary{}, false
	}
	payload := raw[progCacheHeaderSz:]
	if crc32.ChecksumIEEE(payload) != wantCRC {
		return cachedProgramBinary{}, false
	}
	return cachedProgramBinary{format: format, data: payload}, true
}

func (c *programDiskCache) get(key string) (cachedProgramBinary, bool) {
	if v, ok := c.mem.Load(key); ok {
		return v.(cachedProgramBinary), true
	}
	p := c.path(key)
	raw, err := os.ReadFile(p)
	if err != nil {
		return cachedProgramBinary{}, false
	}
	bin, ok := decodeProgramBinary(raw)
	if !ok {
		_ = os.Remove(p)
		return cachedProgramBinary{}, false
	}
	c.mem.Store(key, bin)
	return bin, true
}

func (c *programDiskCache) remove(key string) {
	c.mem.Delete(key)
	_ = os.Remove(c.path(key))
}

func (c *programDiskCache) put(key string, format uint32, data []byte) {
	if len(data) == 0 || len(data) > progCacheMaxEntry {
		return
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	c.mem.Store(key, cachedProgramBinary{format: format, data: cp})
	c.writeOnce.Do(func() {
		c.writeCh = make(chan programWriteReq, progCacheQueueCap)
		go c.writer()
	})
	select {
	case c.writeCh <- programWriteReq{key: key, format: format, data: cp}:
	default:
		// Never block the GL thread if disk I/O falls behind.
	}
}

func (c *programDiskCache) writer() {
	for req := range c.writeCh {
		c.writeSync(req.key, req.format, req.data)
	}
}

func (c *programDiskCache) writeSync(key string, format uint32, data []byte) {
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return
	}
	dst := c.path(key)
	tmp, err := os.CreateTemp(c.dir, ".tmp-*.bin")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	encoded := encodeProgramBinary(format, data)
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	c.prune(progCacheMaxFiles, progCacheMaxBytes)
}

func (c *programDiskCache) prune(maxFiles int, maxBytes int64) {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	type fileMeta struct {
		path    string
		size    int64
		modTime time.Time
	}
	var files []fileMeta
	var total int64
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".bin" {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, fileMeta{
			path:    filepath.Join(c.dir, e.Name()),
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		total += info.Size()
	}
	if len(files) <= maxFiles && total <= maxBytes {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime.Before(files[j].modTime)
	})
	remaining := len(files)
	for _, f := range files {
		if remaining <= maxFiles && total <= maxBytes {
			break
		}
		if os.Remove(f.path) == nil {
			remaining--
			total -= f.size
		}
	}
}

// defaultGeneralClassesFor returns the bitmask of batch classes routed to the
// general shader (shader.glsl) on goos. On Android GLES3, specialized glyph
// class programs can silently drop mask glyphs on some drivers/GPUs.
func defaultGeneralClassesFor(goos string) uint32 {
	if goos == "android" {
		return 1<<gpu.ClassGlyph | 1<<gpu.ClassSubpixel
	}
	return 0
}
