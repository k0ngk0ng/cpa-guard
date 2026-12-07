package pii

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/k0ngk0ng/cpa-guard/internal/magpie/redact"
)

const cacheMagic = "pfound02"

const cacheMagic1 = "pfound01"

var saveAfter = 2 * time.Second

type diskState struct {
	mu     sync.Mutex
	loaded string
	timer  *time.Timer
	saving sync.Mutex

	saves sync.WaitGroup
}

func (bk *backend) loadCache() {
	disk, cache := bk.disk, bk.cache
	disk.mu.Lock()
	defer disk.mu.Unlock()
	p := bk.path()
	if disk.loaded == p {
		return
	}
	disk.loaded = p
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	es, err := decodeCache(b)
	if err != nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for _, e := range es {
		if _, ok := cache.m[e.k]; !ok {
			cache.put(e.k, e.fs)
		}
	}
}

func (bk *backend) saveSoon() {
	disk := bk.disk
	disk.mu.Lock()
	defer disk.mu.Unlock()
	if disk.timer == nil {
		disk.saves.Add(1)
		disk.timer = time.AfterFunc(saveAfter, func() {
			defer disk.saves.Done()
			disk.mu.Lock()
			disk.timer = nil
			disk.mu.Unlock()
			bk.saveCache()
		})
	}
}

func (bk *backend) saveCache() error {
	disk, cache := bk.disk, bk.cache
	disk.saving.Lock()
	defer disk.saving.Unlock()
	cache.mu.Lock()
	b := encodeCache(cache)
	cache.mu.Unlock()
	p := bk.path()
	f, err := os.CreateTemp(filepath.Dir(p), "found-*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), p)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

func encodeCache(c *lru) []byte {
	var b bytes.Buffer
	b.WriteString(cacheMagic)
	put := func(v any) { binary.Write(&b, binary.LittleEndian, v) }
	put(uint32(c.ll.Len()))
	for e := c.ll.Back(); e != nil; e = e.Prev() {
		en := e.Value.(*entry)
		b.Write(en.k[:])
		put(uint16(len(en.fs)))
		for _, f := range en.fs {
			label := f.Label
			if len(label) > 255 {
				label = label[:255]
			}
			put(uint32(f.Start))
			put(uint32(f.End))
			put(float32(f.Score))
			b.WriteByte(byte(len(label)))
			b.WriteString(label)
		}
	}
	return b.Bytes()
}

var errBadCache = errors.New("not a cache file")

func decodeCache(b []byte) ([]entry, error) {
	scored := bytes.HasPrefix(b, []byte(cacheMagic))
	if !scored && !bytes.HasPrefix(b, []byte(cacheMagic1)) {
		return nil, errBadCache
	}
	r := bufio.NewReader(bytes.NewReader(b[len(cacheMagic):]))
	var n uint32
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return nil, err
	}
	if n > uint32(len(b)/34) {
		return nil, errBadCache
	}
	out := make([]entry, 0, n)
	for i := uint32(0); i < n; i++ {
		var e entry
		if _, err := io.ReadFull(r, e.k[:]); err != nil {
			return nil, err
		}
		var spans uint16
		if err := binary.Read(r, binary.LittleEndian, &spans); err != nil {
			return nil, err
		}
		for j := uint16(0); j < spans; j++ {
			var se [2]uint32
			if err := binary.Read(r, binary.LittleEndian, &se); err != nil {
				return nil, err
			}
			score := float32(1)
			if scored {
				if err := binary.Read(r, binary.LittleEndian, &score); err != nil {
					return nil, err
				}
				if !(score >= 0 && score <= 1) {
					return nil, errBadCache
				}
			}
			l, err := r.ReadByte()
			if err != nil {
				return nil, err
			}
			label := make([]byte, l)
			if _, err := io.ReadFull(r, label); err != nil {
				return nil, err
			}
			if se[0] >= se[1] {
				return nil, errBadCache
			}
			e.fs = append(e.fs, redact.Found{Start: int(se[0]), End: int(se[1]), Label: string(label), Score: float64(score)})
		}
		out = append(out, e)
	}
	if _, err := r.ReadByte(); err != io.EOF {
		return nil, errBadCache
	}
	return out, nil
}
