// Package wire uses big-endian length frames for control messages and
// size-delimited compressed binary streams for content.
package wire

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"offload.dev/offload/internal/model"
	"os"
	"path/filepath"
	"sync"
)

const MaxFrame = 32 << 20

type Conn struct {
	R   *bufio.Reader
	W   io.Writer
	wmu sync.Mutex
	// Progress optionally counts uncompressed file bytes copied, without changing framing.
	Progress func(int64)
}

func New(r io.Reader, w io.Writer) *Conn { return &Conn{R: bufio.NewReaderSize(r, 65536), W: w} }
func Write(w io.Writer, x any) error {
	b, e := json.Marshal(x)
	if e != nil {
		return e
	}
	if len(b) > MaxFrame {
		return errors.New("frame too large")
	}
	if e = binary.Write(w, binary.BigEndian, uint32(len(b))); e != nil {
		return e
	}
	_, e = w.Write(b)
	return e
}
func (c *Conn) Send(x any) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return Write(c.W, x)
}
func (c *Conn) Read(x any) error {
	var n uint32
	if e := binary.Read(c.R, binary.BigEndian, &n); e != nil {
		return e
	}
	if n == 0 || n > MaxFrame {
		return fmt.Errorf("invalid frame size %d", n)
	}
	b := make([]byte, n)
	if _, e := io.ReadFull(c.R, b); e != nil {
		return e
	}
	return json.Unmarshal(b, x)
}

type counter func(int64)

func (count counter) Write(p []byte) (int, error) {
	count(int64(len(p)))
	return len(p), nil
}

func (c *Conn) track(w io.Writer) io.Writer {
	if c.Progress == nil {
		return w
	}
	return io.MultiWriter(w, counter(c.Progress))
}

func (c *Conn) Upload(root *os.Root, files []model.File) error {
	z, _ := gzip.NewWriterLevel(c.W, gzip.BestSpeed)
	for _, f := range files {
		if !f.Valid() || f.Link != "" {
			return errors.New("invalid request for file")
		}
		r, e := root.Open(f.Path)
		if e != nil {
			return e
		}
		_, e = io.CopyN(c.track(z), r, f.Size)
		r.Close()
		if e != nil {
			return e
		}
	}
	return z.Close()
}

// Receive validates each file before atomically installing it in the staging root.
func (c *Conn) Receive(root *os.Root, files []model.File, byHash bool) error {
	z, e := gzip.NewReader(c.R)
	if e != nil {
		return e
	}
	defer z.Close()
	z.Multistream(false)
	for _, f := range files {
		if !f.Valid() || f.Link != "" {
			return errors.New("invalid transfer metadata")
		}
		dest := f.Path
		if byHash {
			dest = f.Hash
		}
		if e = root.MkdirAll(filepath.Dir(dest), 0700); e != nil {
			return e
		}
		tmp := dest + ".part"
		w, e := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		h := sha256.New()
		_, e = io.CopyN(c.track(io.MultiWriter(w, h)), z, f.Size)
		if ce := w.Close(); e == nil {
			e = ce
		}
		if e == nil && hex.EncodeToString(h.Sum(nil)) != f.Hash {
			e = fmt.Errorf("checksum mismatch: %s", f.Path)
		}
		if e == nil {
			e = root.Rename(tmp, dest)
		}
		if e != nil {
			root.Remove(tmp)
			return e
		}
	}
	var b [1]byte
	if n, e := z.Read(b[:]); n != 0 || e != io.EOF {
		return errors.New("bad compressed stream")
	}
	return nil
}
