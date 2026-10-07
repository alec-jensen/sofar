// Package backup is export, backup and restore (S17, S19.5): CSV, JSON and OFX exports, a full encrypted backup that
// restores into an empty instance with an identical state hash, scheduled copies to a local path, WebDAV or an
// S3-compatible store, and the wipe-all action that sits behind step-up and a typed confirmation.
package backup

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"

	"golang.org/x/crypto/argon2"
)

// The archive is: magic, a header (argon2id parameters and salt), then frames. Each frame is up to FrameSize bytes of
// the plaintext stream, sealed with AES-256-GCM under a key derived from the passphrase. The nonce is a counter and
// the "last frame" bit is part of the authenticated data, so a truncated or reordered archive does not open.
const (
	magic     = "SOFARBAK1\n"
	FrameSize = 1 << 20
	saltLen   = 16
	maxFrame  = FrameSize + 64
)

// Argon2id parameters stored in the header, so they can be raised later without breaking old archives.
type kdf struct {
	Time    uint32
	Memory  uint32 // KiB
	Threads uint8
}

var defaultKDF = kdf{Time: 3, Memory: 64 * 1024, Threads: 4}

// ErrBadPassphrase means the archive could not be opened: a wrong passphrase, or damage. The two are not told apart.
var ErrBadPassphrase = errors.New("backup: that passphrase does not open this backup, or the file is damaged")

func deriveKey(pass string, salt []byte, p kdf) []byte {
	return argon2.IDKey([]byte(pass), salt, p.Time, p.Memory, p.Threads, 32)
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func nonce(counter uint64) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[4:], counter)
	return n
}

// Writer encrypts a stream into an archive.
type Writer struct {
	w      io.Writer
	aead   cipher.AEAD
	buf    []byte
	count  uint64
	closed bool
}

// NewWriter writes the header and returns a Writer. Close must be called to write the final frame.
func NewWriter(w io.Writer, passphrase string) (*Writer, error) {
	return newWriter(w, passphrase, defaultKDF)
}

func newWriter(w io.Writer, passphrase string, p kdf) (*Writer, error) {
	if len(passphrase) < 8 {
		return nil, errors.New("backup: use a passphrase of at least 8 characters")
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	aead, err := newAEAD(deriveKey(passphrase, salt, p))
	if err != nil {
		return nil, err
	}
	hdr := []byte(magic)
	hdr = binary.BigEndian.AppendUint32(hdr, p.Time)
	hdr = binary.BigEndian.AppendUint32(hdr, p.Memory)
	hdr = append(hdr, p.Threads)
	hdr = append(hdr, salt...)
	if _, err = w.Write(hdr); err != nil {
		return nil, err
	}
	return &Writer{w: w, aead: aead}, nil
}

func (e *Writer) frame(last bool) error {
	ad := []byte{0}
	if last {
		ad[0] = 1
	}
	sealed := e.aead.Seal(nil, nonce(e.count), e.buf, ad)
	e.count++
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(sealed)))
	if _, err := e.w.Write(l[:]); err != nil {
		return err
	}
	_, err := e.w.Write(sealed)
	e.buf = e.buf[:0]
	return err
}

// Write buffers plaintext and seals full frames.
func (e *Writer) Write(p []byte) (int, error) {
	if e.closed {
		return 0, errors.New("backup: writer is closed")
	}
	n := len(p)
	for len(p) > 0 {
		room := FrameSize - len(e.buf)
		take := min(room, len(p))
		e.buf = append(e.buf, p[:take]...)
		p = p[take:]
		if len(e.buf) == FrameSize {
			if err := e.frame(false); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

// Close seals the final frame (possibly empty), which marks the true end of the archive.
func (e *Writer) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	return e.frame(true)
}

// Reader decrypts an archive back into the stream.
type Reader struct {
	r     io.Reader
	aead  cipher.AEAD
	count uint64
	buf   []byte
	done  bool
}

// NewReader reads the header and derives the key. A wrong passphrase shows on the first Read.
func NewReader(r io.Reader, passphrase string) (*Reader, error) {
	hdr := make([]byte, len(magic)+4+4+1+saltLen)
	if _, err := io.ReadFull(r, hdr); err != nil || string(hdr[:len(magic)]) != magic {
		return nil, errors.New("backup: that is not a sofar backup")
	}
	h := hdr[len(magic):]
	p := kdf{Time: binary.BigEndian.Uint32(h[0:4]), Memory: binary.BigEndian.Uint32(h[4:8]), Threads: h[8]}
	if p.Time < 1 || p.Time > 20 || p.Memory < 1024 || p.Memory > 1<<21 || p.Threads < 1 {
		return nil, errors.New("backup: that is not a sofar backup")
	}
	aead, err := newAEAD(deriveKey(passphrase, h[9:], p))
	if err != nil {
		return nil, err
	}
	return &Reader{r: r, aead: aead}, nil
}

func (d *Reader) next() error {
	var l [4]byte
	if _, err := io.ReadFull(d.r, l[:]); err != nil {
		return ErrBadPassphrase // no final frame: truncated
	}
	n := binary.BigEndian.Uint32(l[:])
	if n < 16 || n > maxFrame {
		return ErrBadPassphrase
	}
	sealed := make([]byte, n)
	if _, err := io.ReadFull(d.r, sealed); err != nil {
		return ErrBadPassphrase
	}
	// try as a middle frame first, then as the last
	for _, last := range []byte{0, 1} {
		if plain, err := d.aead.Open(nil, nonce(d.count), sealed, []byte{last}); err == nil {
			d.count++
			d.buf = plain
			d.done = last == 1
			return nil
		}
	}
	return ErrBadPassphrase
}

// Read returns plaintext. At the real end it returns io.EOF; an archive cut short is an error, never a short success.
func (d *Reader) Read(p []byte) (int, error) {
	for len(d.buf) == 0 {
		if d.done {
			return 0, io.EOF
		}
		if err := d.next(); err != nil {
			return 0, err
		}
	}
	n := copy(p, d.buf)
	d.buf = d.buf[n:]
	return n, nil
}
