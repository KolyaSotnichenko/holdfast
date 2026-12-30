package p2p

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"

	"github.com/KolyaSotnichenko/holdfast/internal/net"
)

// writeFrame пише довжину й повідомлення (NET-2a).
func writeFrame(w io.Writer, raw []byte) error {
	frame := binary.AppendUvarint(make([]byte, 0, len(raw)+binary.MaxVarintLen32), uint64(len(raw)))
	_, err := w.Write(append(frame, raw...))
	return err
}

type frameReader struct{ r *bufio.Reader }

func newFrameReader(r io.Reader) frameReader { return frameReader{bufio.NewReader(r)} }

// next читає один кадр. Пам'ять виділяється в міру надходження байтів, а не за
// обіцяною довжиною.
func (f frameReader) next(limit uint64) ([]byte, error) {
	n, err := binary.ReadUvarint(f.r)
	if err != nil {
		return nil, err
	}
	if n > limit {
		return nil, net.ErrMessage
	}
	var buf bytes.Buffer
	if m, err := io.CopyN(&buf, f.r, int64(n)); err != nil {
		if m < int64(n) && err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return buf.Bytes(), nil
}
