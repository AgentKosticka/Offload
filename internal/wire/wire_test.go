package wire

import (
	"bytes"
	"io"
	"offload.dev/offload/internal/model"
	"os"
	"testing"
)

func TestFrames(t *testing.T) {
	for _, b := range [][]byte{{0, 0, 0, 0}, {255, 255, 255, 255}, {0, 0, 0, 1}, {0, 0, 0, 1, '{'}} {
		if New(bytes.NewReader(b), io.Discard).Read(&model.Event{}) == nil {
			t.Fatal("invalid frame accepted")
		}
	}
	var b bytes.Buffer
	c := New(&b, &b)
	for i := range 5 {
		if e := c.Send(model.Event{Code: i}); e != nil {
			t.Fatal(e)
		}
	}
	for i := range 5 {
		var ev model.Event
		if e := c.Read(&ev); e != nil || ev.Code != i {
			t.Fatal(i, e)
		}
	}
}
func TestTransfer(t *testing.T) {
	src, _ := os.OpenRoot(t.TempDir())
	defer src.Close()
	dst, _ := os.OpenRoot(t.TempDir())
	defer dst.Close()
	p := "Zkouška space"
	data := bytes.Repeat([]byte{0, 255, 32, 1}, 20000)
	if e := src.WriteFile(p, data, 0600); e != nil {
		t.Fatal(e)
	}
	f := model.File{Path: p, Hash: model.Hash(data), Size: int64(len(data))}
	var b bytes.Buffer
	c := New(&b, &b)
	var copied int64
	c.Progress = func(n int64) { copied += n }
	if e := c.Upload(src, []model.File{f}); e != nil {
		t.Fatal(e)
	}
	if copied != f.Size {
		t.Fatal("upload count", copied)
	}
	copied = 0
	orig := bytes.Clone(b.Bytes())
	var plain bytes.Buffer
	if err := New(&plain, &plain).Upload(src, []model.File{f}); err != nil || !bytes.Equal(plain.Bytes(), orig) {
		t.Fatal("progress changed wire bytes", err)
	}
	if e := c.Receive(dst, []model.File{f}, false); e != nil {
		t.Fatal(e)
	}
	if copied != f.Size {
		t.Fatal("download count", copied)
	}
	got, _ := dst.ReadFile(p)
	if !bytes.Equal(got, data) {
		t.Fatal("content changed")
	}
	for _, in := range [][]byte{orig[:len(orig)/2], orig} {
		f.Hash = model.Hash([]byte("other"))
		if e := New(bytes.NewReader(in), io.Discard).Receive(dst, []model.File{f}, true); e == nil {
			t.Fatal("corrupt transfer accepted")
		}
		if _, e := dst.Stat(f.Hash + ".part"); !os.IsNotExist(e) {
			t.Fatal("partial file retained")
		}
	}
}
