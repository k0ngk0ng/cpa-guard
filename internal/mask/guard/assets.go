package guard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const Revision = "7216b6a3b897ef903d4b1ba367ae6fb95b0fa5e4"

type asset struct {
	name   string
	size   int64
	digest string
}

var files = []asset{
	{"model_int8.onnx", 330781, "0a070d3113615e33ba3b84d6bd486f663a377c04c4b056e7381732179f51832a"},
	{"model_int8.onnx_data", 37124608, "0ba34216ceead01e0ae2dfd8e46d52b67e7aee80b04f722d9b758613a91c0067"},
	{"tokenizer.json", 1502881, "0cf3b235ef125658015a6c8026a5fe6f28088bf825101a990ec18a10200feef4"},
}

func (a asset) read(r io.Reader) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(r, a.size+1))
	if e != nil {
		return nil, e
	}
	if int64(len(b)) != a.size {
		return nil, fmt.Errorf("%s has incorrect size", a.name)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != a.digest {
		return nil, fmt.Errorf("%s failed SHA-256 verification", a.name)
	}
	return b, nil
}

func (a asset) local(dir string) ([]byte, error) {
	f, e := os.Open(filepath.Join(dir, a.name))
	if e != nil {
		return nil, e
	}
	defer f.Close()
	return a.read(f)
}

func Open(dir string) (*Model, error) {
	for _, a := range files {
		if _, err := a.local(dir); err != nil {
			return nil, err
		}
	}
	return Load(dir)
}

func Installed(dir string) bool {
	for _, asset := range files {
		info, err := os.Stat(filepath.Join(dir, asset.name))
		if err != nil || !info.Mode().IsRegular() || info.Size() != asset.size {
			return false
		}
	}
	return true
}

func Install(ctx context.Context, dir string) error {
	if e := os.MkdirAll(dir, 0755); e != nil {
		return e
	}
	client := &http.Client{Timeout: 4 * time.Minute}
	for _, a := range files {
		if _, e := a.local(dir); e == nil {
			continue
		}
		if e := a.download(ctx, dir, client); e != nil {
			return e
		}
	}
	return nil
}

func (a asset) download(ctx context.Context, dir string, client *http.Client) error {
	base := "https://huggingface.co/QuantumNous/astrlink-guard/resolve/" + Revision + "/int8/"
	req, e := http.NewRequestWithContext(ctx, "GET", base+a.name, nil)
	if e != nil {
		return e
	}
	res, e := client.Do(req)
	if e != nil {
		return fmt.Errorf("could not download %s: %w", a.name, e)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("downloading %s: HTTP %d", a.name, res.StatusCode)
	}
	b, e := a.read(res.Body)
	if e != nil {
		return e
	}
	tmp, e := os.CreateTemp(dir, ".download-*")
	if e != nil {
		return e
	}
	defer os.Remove(tmp.Name())
	if e = tmp.Chmod(0644); e != nil {
		tmp.Close()
		return e
	}
	_, e = tmp.Write(b)
	if e = errors.Join(e, tmp.Close()); e != nil {
		return e
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, a.name))
}
