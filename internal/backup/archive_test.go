package backup

import (
	"bytes"
	"crypto/rand"
	"io"
	"testing"
)

var fast = kdf{Time: 1, Memory: 1024, Threads: 1}

func seal(t *testing.T, data []byte, pass string) []byte {
	var b bytes.Buffer
	w, err := newWriter(&b, pass, fast)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestS19_5_ArchiveRoundTripsAcrossFrames(t *testing.T) {
	for _, n := range []int{0, 1, FrameSize - 1, FrameSize, FrameSize + 1, 3*FrameSize + 17} {
		data := make([]byte, n)
		rand.Read(data)
		enc := seal(t, data, "correct horse battery")
		if n > 100 && bytes.Contains(enc, data[:64]) {
			t.Fatal("the plaintext is not in the archive")
		}
		r, err := NewReader(bytes.NewReader(enc), "correct horse battery")
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("%d bytes: %v", n, err)
		}
	}
}

func TestS19_5_ArchiveRefusesWrongPassphraseTruncationAndTampering(t *testing.T) {
	data := make([]byte, 2*FrameSize+5)
	rand.Read(data)
	enc := seal(t, data, "correct horse battery")
	read := func(b []byte, pass string) error {
		r, err := NewReader(bytes.NewReader(b), pass)
		if err != nil {
			return err
		}
		_, err = io.ReadAll(r)
		return err
	}
	if err := read(enc, "wrong passphrase!!"); err == nil {
		t.Fatal("a wrong passphrase must not open it")
	}
	if err := read(enc[:len(enc)-100], "correct horse battery"); err == nil {
		t.Fatal("a cut-short archive is an error, never a short success")
	}
	hdr := len(magic) + 9 + saltLen
	frame1 := 4 + FrameSize + 16
	if err := read(enc[:hdr+frame1], "correct horse battery"); err == nil {
		t.Fatal("an archive cut at a frame boundary has no final frame")
	}
	tampered := append([]byte(nil), enc...)
	tampered[hdr+100] ^= 1
	if err := read(tampered, "correct horse battery"); err == nil {
		t.Fatal("a flipped bit is caught")
	}
	// frames cannot be reordered
	swapped := append(append(append([]byte(nil), enc[:hdr]...), enc[hdr+frame1:hdr+2*frame1]...), enc[hdr:hdr+frame1]...)
	swapped = append(swapped, enc[hdr+2*frame1:]...)
	if err := read(swapped, "correct horse battery"); err == nil {
		t.Fatal("reordered frames are caught")
	}
	if _, err := NewReader(bytes.NewReader([]byte("not a backup at all, sorry")), "x"); err == nil {
		t.Fatal("not a backup")
	}
	var b bytes.Buffer
	if _, err := NewWriter(&b, "short"); err == nil {
		t.Fatal("a passphrase of at least 8 characters")
	}
}
