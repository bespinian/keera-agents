package pdf

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"encoding/ascii85"
	"errors"
	"io"
)

// errImage is a stream compressed as an image, which holds no text.
var errImage = errors.New("pdf: image data")

// decode returns a stream's data, decrypted and decompressed.
func (d *doc) decode(s *stream) ([]byte, error) {
	data := s.raw
	// Cross-reference streams are never encrypted.
	if d.crypt != nil && s.dict["Type"] != name("XRef") {
		data = d.crypt.decrypt(s.num, s.gen, data)
	}
	var filters []any
	var parms []any
	switch f := d.resolve(s.dict["Filter"]).(type) {
	case name:
		filters = []any{f}
		parms = []any{d.resolve(s.dict["DecodeParms"])}
	case array:
		filters = f
		parms, _ = d.resolve(s.dict["DecodeParms"]).(array)
	}
	for i, f := range filters {
		var p dict
		if i < len(parms) {
			p = d.dict(parms[i])
		}
		out, err := unfilter(d.resolve(f), p, data, d.left)
		if err != nil {
			return nil, err
		}
		data = out
	}
	if len(data) > d.left {
		return nil, ErrTooLarge
	}
	d.left -= len(data)
	return data, nil
}

func unfilter(f any, p dict, data []byte, limit int) ([]byte, error) {
	var out []byte
	var err error
	switch f {
	case name("FlateDecode"), name("Fl"):
		out, err = inflate(data, limit)
	case name("LZWDecode"), name("LZW"):
		early := 1
		if e, ok := p["EarlyChange"].(int); ok {
			early = e
		}
		out, err = unlzw(data, early, limit)
	case name("ASCIIHexDecode"), name("AHx"):
		l := &lexer{b: append(append([]byte("<"), data...), '>')}
		return l.hex(), nil
	case name("ASCII85Decode"), name("A85"):
		return unascii85(data, limit)
	case name("RunLengthDecode"), name("RL"):
		return unrunlength(data, limit)
	case name("Crypt"):
		return data, nil
	default:
		return nil, errImage
	}
	if err != nil {
		return nil, err
	}
	return unpredict(out, p)
}

// inflate reads zlib data, or raw deflate data from writers that leave the
// header out. Damaged data is read as far as it goes, as viewers do.
func inflate(data []byte, limit int) ([]byte, error) {
	var r io.Reader
	if zr, err := zlib.NewReader(bytes.NewReader(data)); err == nil {
		r = zr
	} else {
		r = flate.NewReader(bytes.NewReader(data))
	}
	out, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if len(out) > limit {
		return nil, ErrTooLarge
	}
	if err != nil && len(out) == 0 {
		return nil, err
	}
	return out, nil
}

// unlzw reads LZW data as PDF writes it: codes of 9 to 12 bits, most
// significant bit first, widening one code early unless early is 0.
func unlzw(data []byte, early, limit int) ([]byte, error) {
	const clear, eod = 256, 257
	table := make([][]byte, 258, 4096)
	for i := range 256 {
		table[i] = []byte{byte(i)}
	}
	width := 9
	var out, prev []byte
	var buf uint32
	bits, i := 0, 0
	for {
		for bits < width && i < len(data) {
			buf = buf<<8 | uint32(data[i])
			i++
			bits += 8
		}
		if bits < width {
			return out, nil
		}
		code := int(buf>>(bits-width)) & (1<<width - 1)
		bits -= width
		switch code {
		case clear:
			table, width, prev = table[:258], 9, nil
			continue
		case eod:
			return out, nil
		}
		var e []byte
		switch {
		case code < len(table) && table[code] != nil:
			e = table[code]
		case code == len(table) && prev != nil:
			e = append(append([]byte{}, prev...), prev[0])
		default:
			return out, nil
		}
		out = append(out, e...)
		if len(out) > limit {
			return nil, ErrTooLarge
		}
		if prev != nil && len(table) < 4096 {
			table = append(table, append(append([]byte{}, prev...), e[0]))
		}
		prev = e
		switch n := len(table) + early; {
		case n >= 2048:
			width = 12
		case n >= 1024:
			width = 11
		case n >= 512:
			width = 10
		default:
			width = 9
		}
	}
}

// unascii85 reads ASCII85 data. Each z is four zero bytes, so the output
// is bounded by limit, not by the input's length.
func unascii85(data []byte, limit int) ([]byte, error) {
	data = bytes.TrimPrefix(bytes.TrimSpace(data), []byte("<~"))
	// ~ only starts the end marker, ~>.
	if i := bytes.IndexByte(data, '~'); i >= 0 {
		data = data[:i]
	}
	out, err := io.ReadAll(io.LimitReader(ascii85.NewDecoder(bytes.NewReader(data)), int64(limit)+1))
	if len(out) > limit {
		return nil, ErrTooLarge
	}
	return out, err
}

func unrunlength(data []byte, limit int) ([]byte, error) {
	var out []byte
	for i := 0; i < len(data); {
		n := int(data[i])
		i++
		switch {
		case n == 128:
			return out, nil
		case n < 128:
			end := min(i+n+1, len(data))
			out = append(out, data[i:end]...)
			i = end
		case i < len(data):
			out = append(out, bytes.Repeat(data[i:i+1], 257-n)...)
			i++
		}
		if len(out) > limit {
			return nil, ErrTooLarge
		}
	}
	return out, nil
}

// unpredict undoes the PNG and TIFF predictors that cross-reference
// streams, and some others, use.
func unpredict(data []byte, p dict) ([]byte, error) {
	pred, _ := p["Predictor"].(int)
	if pred < 2 {
		return data, nil
	}
	colors, bpc, columns := 1, 8, 1
	if v, ok := p["Colors"].(int); ok && v > 0 && v <= 32 {
		colors = v
	}
	if v, ok := p["BitsPerComponent"].(int); ok && v > 0 && v <= 16 {
		bpc = v
	}
	if v, ok := p["Columns"].(int); ok && v > 0 && v <= 1<<16 {
		columns = v
	}
	bpp := max(1, colors*bpc/8)
	row := (colors*bpc*columns + 7) / 8
	if pred == 2 {
		if bpc != 8 {
			return data, nil
		}
		out := append([]byte{}, data...)
		for start := 0; start < len(out); start += row {
			end := min(start+row, len(out))
			for i := start + bpp; i < end; i++ {
				out[i] += out[i-bpp]
			}
		}
		return out, nil
	}
	out := make([]byte, 0, len(data))
	prior, cur := make([]byte, row), make([]byte, row)
	for start := 0; start < len(data); start += row + 1 {
		typ := data[start]
		n := copy(cur, data[start+1:min(start+1+row, len(data))])
		clear(cur[n:])
		for i := range cur {
			var left, upLeft byte
			if i >= bpp {
				left, upLeft = cur[i-bpp], prior[i-bpp]
			}
			up := prior[i]
			switch typ {
			case 1:
				cur[i] += left
			case 2:
				cur[i] += up
			case 3:
				cur[i] += byte((int(left) + int(up)) / 2)
			case 4:
				cur[i] += paeth(left, up, upLeft)
			}
		}
		out = append(out, cur[:n]...)
		prior, cur = cur, prior
	}
	return out, nil
}

func paeth(a, b, c byte) byte {
	p := int(a) + int(b) - int(c)
	pa, pb, pc := abs(p-int(a)), abs(p-int(b)), abs(p-int(c))
	switch {
	case pa <= pb && pa <= pc:
		return a
	case pb <= pc:
		return b
	}
	return c
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
