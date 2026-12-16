package activity

import (
	"database/sql/driver"
	_ "embed"
	"fmt"
	"sync"

	"github.com/klauspost/compress/zstd"
	"modernc.org/sqlite"
)

// Formats of events.body (events.fmt). The hash chain is over the plain JSON.
const (
	fmtPlain = 0 // plain JSON: bodies that zstd does not make smaller
	fmtZstd2 = 2 // zstd with dictionary 2; a new dictionary gets the next number
)

// dict2 is trained on scripted sessions (docs/activity.md). Never change it: fmtZstd2 rows need it.
//
//go:embed zstd-2.dict
var dict2 []byte

var codec = sync.OnceValues(func() (*zstdCodec, error) {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderDict(dict2), zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithEncoderConcurrency(1), zstd.WithZeroFrames(true), zstd.WithSingleSegment(true)) // the CRC makes damage an error
	if err != nil {
		return nil, err
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderDicts(dict2), zstd.WithDecoderMaxMemory(maxBody))
	if err != nil {
		return nil, err
	}
	return &zstdCodec{enc: enc, dec: dec}, nil
})

// maxBody bounds the plain size of one entry when it is decoded.
const maxBody = 16 << 20

type zstdCodec struct {
	enc *zstd.Encoder
	dec *zstd.Decoder
}

// encodeBody returns the stored form of the plain JSON of an entry and its
// format. EncodeAll and DecodeAll are safe for concurrent use.
func encodeBody(plain []byte) ([]byte, int) {
	c, err := codec()
	if err != nil {
		return plain, fmtPlain
	}
	z := c.enc.EncodeAll(plain, make([]byte, 0, len(plain)/2))
	if len(z) >= len(plain) {
		return plain, fmtPlain
	}
	return z, fmtZstd2
}

// decodeBody returns the plain JSON of a stored body.
func decodeBody(format int64, stored []byte) ([]byte, error) {
	switch format {
	case fmtPlain:
		return stored, nil
	case fmtZstd2:
		c, err := codec()
		if err != nil {
			return nil, err
		}
		plain, err := c.dec.DecodeAll(stored, nil)
		if err != nil {
			return nil, fmt.Errorf("the compressed entry is damaged (zstd: %w)", err)
		}
		return plain, nil
	}
	return nil, fmt.Errorf("the entry has the unknown format %d (a newer Knoll wrote it)", format)
}

// The SQL function knoll_activity_body(fmt, body) is the plain JSON of a
// row, for the text search.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("knoll_activity_body", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		format, _ := args[0].(int64)
		var stored []byte
		switch v := args[1].(type) {
		case []byte:
			stored = v
		case string:
			stored = []byte(v)
		}
		plain, err := decodeBody(format, stored)
		if err != nil {
			return nil, err
		}
		return string(plain), nil
	})
}
