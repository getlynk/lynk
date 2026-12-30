package simulator

import (
	"encoding/binary"
	"errors"
	"io"

	"golang.org/x/sys/unix"
)

// micros is the time that the engine and this program share.
func micros() uint32 {
	var t unix.Timespec
	if err := unix.ClockGettime(clockID, &t); err != nil {
		panic(err)
	}
	return uint32(t.Nano() / 1000)
}

// The engine and this program exchange messages with a length in front.
func readMessage(r io.Reader) ([]byte, error) {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(head[:])
	if n == 0 || n > (2<<20)+header {
		return nil, errors.New("the engine sent a message of an impossible length")
	}
	p := make([]byte, n)
	_, err := io.ReadFull(r, p)
	return p, err
}

func writeMessage(w io.Writer, p []byte) error {
	b := make([]byte, 4+len(p))
	binary.BigEndian.PutUint32(b, uint32(len(p)))
	copy(b[4:], p)
	_, err := w.Write(b)
	return err
}
