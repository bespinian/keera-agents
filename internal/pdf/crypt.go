package pdf

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5" //nolint:gosec // PDF's standard security handler is built on MD5 and RC4.
	"crypto/rc4" //nolint:gosec // as above
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"hash"
)

// Many PDFs are encrypted only to restrict printing or copying: they open
// without a password, with the empty user password. Those are read here;
// one that asks for a password is ErrEncrypted.

type method int

const (
	methodNone method = iota
	methodRC4
	methodAES
	methodAES256
)

type crypt struct {
	key    []byte
	method method
}

// padding is the standard security handler's password padding.
var padding = []byte{
	0x28, 0xBF, 0x4E, 0x5E, 0x4E, 0x75, 0x8A, 0x41, 0x64, 0x00, 0x4E, 0x56, 0xFF, 0xFA, 0x01, 0x08,
	0x2E, 0x2E, 0x00, 0xB6, 0xD0, 0x68, 0x3E, 0x80, 0x2F, 0x0C, 0xA9, 0xFE, 0x64, 0x53, 0x69, 0x7A,
}

func newCrypt(d *doc, enc, trailer dict) (*crypt, error) {
	if enc == nil || enc["Filter"] != name("Standard") {
		return nil, ErrEncrypted
	}
	v, _ := enc["V"].(int)
	r, _ := enc["R"].(int)
	o, _ := d.resolve(enc["O"]).([]byte)
	u, _ := d.resolve(enc["U"]).([]byte)
	p, _ := enc["P"].(int)
	length := 40
	if l, ok := enc["Length"].(int); ok && l >= 40 && l <= 128 {
		length = l
	}
	c := &crypt{method: methodRC4}
	if v == 4 || v == 5 {
		c.method = methodNone
		stmf, _ := enc["StmF"].(name)
		if cf := d.dict(d.dict(enc["CF"])[stmf]); stmf != "Identity" && cf != nil {
			switch cf["CFM"] {
			case name("V2"):
				c.method = methodRC4
			case name("AESV2"):
				c.method = methodAES
			case name("AESV3"):
				c.method = methodAES256
			}
			// CF's Length is in bytes, though some writers give bits.
			if l, ok := cf["Length"].(int); ok {
				if l <= 16 {
					l *= 8
				}
				if l >= 40 && l <= 128 {
					length = l
				}
			}
		}
		if v == 4 && c.method != methodRC4 {
			length = 128
		}
	}
	if v >= 5 || r >= 5 {
		ue, _ := d.resolve(enc["UE"]).([]byte)
		key, ok := keyAES256(u, ue, r)
		if !ok {
			return nil, ErrEncrypted
		}
		c.key = key
		if c.method != methodNone {
			c.method = methodAES256
		}
		return c, nil
	}
	var id []byte
	if ids, ok := d.resolve(trailer["ID"]).(array); ok && len(ids) > 0 {
		id, _ = d.resolve(ids[0]).([]byte)
	}
	encryptMeta := true
	if b, ok := enc["EncryptMetadata"].(bool); ok {
		encryptMeta = b
	}
	n := length / 8
	if r == 2 {
		n = 5
	}
	key := fileKey(o, uint32(p), id, n, r, encryptMeta)
	if !userOK(key, u, id, r) {
		return nil, ErrEncrypted
	}
	c.key = key
	return c, nil
}

// fileKey is algorithm 2 of the standard handler, for the empty password.
func fileKey(o []byte, p uint32, id []byte, n, r int, encryptMeta bool) []byte {
	h := md5.New() //nolint:gosec // see the import
	h.Write(padding)
	h.Write(o[:min(32, len(o))])
	_ = binary.Write(h, binary.LittleEndian, p)
	h.Write(id)
	if r >= 4 && !encryptMeta {
		h.Write([]byte{0xff, 0xff, 0xff, 0xff})
	}
	sum := h.Sum(nil)
	if r >= 3 {
		for range 50 {
			s := md5.Sum(sum[:n]) //nolint:gosec // see the import
			sum = s[:]
		}
	}
	return sum[:n]
}

// userOK checks the key against U: the empty password is the user's.
func userOK(key, u []byte, id []byte, r int) bool {
	if r == 2 {
		return len(u) >= 32 && bytes.Equal(rc4Crypt(key, padding), u[:32])
	}
	h := md5.New() //nolint:gosec // see the import
	h.Write(padding)
	h.Write(id)
	x := rc4Crypt(key, h.Sum(nil))
	for i := 1; i <= 19; i++ {
		k := make([]byte, len(key))
		for j := range key {
			k[j] = key[j] ^ byte(i)
		}
		x = rc4Crypt(k, x)
	}
	return len(u) >= 16 && bytes.Equal(x, u[:16])
}

func rc4Crypt(key, data []byte) []byte {
	c, err := rc4.NewCipher(key) //nolint:gosec // see the import
	if err != nil {
		return nil
	}
	out := make([]byte, len(data))
	c.XORKeyStream(out, data)
	return out
}

// keyAES256 checks the empty password against U and unwraps the file key
// from UE, for revisions 5 and 6.
func keyAES256(u, ue []byte, r int) ([]byte, bool) {
	if len(u) < 48 || len(ue) < 32 {
		return nil, false
	}
	hashOf := func(salt []byte) []byte {
		if r == 5 {
			s := sha256.Sum256(salt)
			return s[:]
		}
		return hash2B(salt)
	}
	if !bytes.Equal(hashOf(u[32:40]), u[:32]) {
		return nil, false
	}
	block, err := aes.NewCipher(hashOf(u[40:48]))
	if err != nil {
		return nil, false
	}
	key := make([]byte, 32)
	cipher.NewCBCDecrypter(block, make([]byte, 16)).CryptBlocks(key, ue[:32])
	return key, true
}

// hash2B is algorithm 2.B of ISO 32000-2, for the empty password and no
// user key.
func hash2B(salt []byte) []byte {
	s := sha256.Sum256(salt)
	k := s[:]
	var e []byte
	for i := 0; i < 64 || int(e[len(e)-1]) > i-32; i++ {
		k1 := bytes.Repeat(k, 64)
		block, _ := aes.NewCipher(k[:16])
		e = make([]byte, len(k1))
		cipher.NewCBCEncrypter(block, k[16:32]).CryptBlocks(e, k1)
		// The first 16 bytes as a number, modulo 3, is their sum modulo 3,
		// as 256 is 1 modulo 3.
		sum := 0
		for _, b := range e[:16] {
			sum += int(b)
		}
		var h hash.Hash
		switch sum % 3 {
		case 0:
			h = sha256.New()
		case 1:
			h = sha512.New384()
		default:
			h = sha512.New()
		}
		h.Write(e)
		k = h.Sum(nil)
	}
	return k[:32]
}

func (c *crypt) decrypt(num, gen int, data []byte) []byte {
	switch c.method {
	case methodNone:
		return data
	case methodAES256:
		return aesCBC(c.key, data)
	}
	k := append([]byte{}, c.key...)
	k = append(k, byte(num), byte(num>>8), byte(num>>16), byte(gen), byte(gen>>8))
	if c.method == methodAES {
		k = append(k, "sAlT"...)
	}
	s := md5.Sum(k) //nolint:gosec // see the import
	key := s[:min(len(c.key)+5, 16)]
	if c.method == methodAES {
		return aesCBC(key, data)
	}
	return rc4Crypt(key, data)
}

// aesCBC decrypts data whose first block is the IV, and drops the padding.
func aesCBC(key, data []byte) []byte {
	block, err := aes.NewCipher(key)
	if err != nil || len(data) < 32 {
		return nil
	}
	body := data[16 : 16+(len(data)-16)/16*16]
	out := make([]byte, len(body))
	cipher.NewCBCDecrypter(block, data[:16]).CryptBlocks(out, body)
	if n := int(out[len(out)-1]); n >= 1 && n <= 16 && n <= len(out) {
		out = out[:len(out)-n]
	}
	return out
}
