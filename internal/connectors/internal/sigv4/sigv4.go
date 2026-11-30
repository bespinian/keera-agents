// Package sigv4 signs requests with AWS Signature Version 4, which AWS and
// every S3-compatible store take.
package sigv4

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Creds sign requests: an access key, and a session token when they come
// from STS.
type Creds struct {
	ID, Secret, Token string
}

const (
	Algorithm = "AWS4-HMAC-SHA256"
	// DateFormat is how X-Amz-Date writes the time.
	DateFormat = "20060102T150405Z"
)

// NewRequest makes a request of body with exactly header, signed with c.
// Without an access key it is left unsigned, as AWS takes a few calls.
func NewRequest(ctx context.Context, method, u string, body []byte, header http.Header,
	c Creds, region, service string, now time.Time,
) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	maps.Copy(req.Header, header)
	if c.ID != "" {
		Sign(req, body, c, region, service, now)
	}
	return req, nil
}

// Sign adds the signature to req, whose body is body. It signs host and
// every header req has, so set them all first.
func Sign(req *http.Request, body []byte, c Creds, region, service string, now time.Time) {
	t := now.UTC()
	req.Header.Set("X-Amz-Date", t.Format(DateFormat))
	if c.Token != "" {
		req.Header.Set("X-Amz-Security-Token", c.Token)
	}
	payload := HexSHA256(body)
	// S3 refuses a request without its payload's hash. The other services
	// do not need it, and AWS's test vectors leave it out.
	if service == "s3" {
		req.Header.Set("X-Amz-Content-Sha256", payload)
	}
	names := []string{"host"}
	for k := range req.Header {
		names = append(names, strings.ToLower(k))
	}
	slices.Sort(names)
	names = slices.Compact(names)
	req.Header.Set("Authorization", Algorithm+" Credential="+c.ID+"/"+scope(t, region, service)+
		", SignedHeaders="+strings.Join(names, ";")+
		", Signature="+Signature(req, names, payload, c.Secret, region, service, t))
}

func scope(t time.Time, region, service string) string {
	return t.Format("20060102") + "/" + region + "/" + service + "/aws4_request"
}

// Signature is the signature of req over the headers names, which are lower
// case and sorted. Fake services in tests check requests with it.
func Signature(req *http.Request, names []string, payload, secret, region, service string, t time.Time) string {
	toSign := Algorithm + "\n" + t.Format(DateFormat) + "\n" + scope(t, region, service) + "\n" +
		HexSHA256([]byte(canonicalRequest(req, names, payload, service == "s3")))
	key := hmacSHA256([]byte("AWS4"+secret), t.Format("20060102"))
	for _, part := range []string{region, service, "aws4_request"} {
		key = hmacSHA256(key, part)
	}
	return hex.EncodeToString(hmacSHA256(key, toSign))
}

func canonicalRequest(req *http.Request, names []string, payload string, s3 bool) string {
	var b strings.Builder
	b.WriteString(req.Method + "\n" + canonicalURI(req.URL, s3) + "\n")
	q, _ := url.ParseQuery(req.URL.RawQuery)
	b.WriteString(EncodeQuery(q) + "\n")
	for _, n := range names {
		v := req.Host
		if v == "" {
			v = req.URL.Host
		}
		if n != "host" {
			vs := req.Header.Values(n)
			for i := range vs {
				vs[i] = strings.Join(strings.Fields(vs[i]), " ")
			}
			v = strings.Join(vs, ",")
		}
		b.WriteString(n + ":" + v + "\n")
	}
	b.WriteString("\n" + strings.Join(names, ";") + "\n" + payload)
	return b.String()
}

// canonicalURI encodes the path once for S3 and twice for the rest, as AWS
// asks. Other services are only ever called at "/" here, so the path needs no
// normalising.
func canonicalURI(u *url.URL, s3 bool) string {
	if u.Path == "" {
		return "/"
	}
	if s3 {
		return URIEncode(u.Path, true)
	}
	return URIEncode(u.EscapedPath(), true)
}

// EncodeQuery is a query as AWS signs it: sorted, with every byte but the
// unreserved ones percent-encoded. Requests send it so, too, so what is
// signed is exactly what is sent.
func EncodeQuery(v url.Values) string {
	var pairs [][2]string
	for k, vs := range v {
		for _, s := range vs {
			pairs = append(pairs, [2]string{URIEncode(k, false), URIEncode(s, false)})
		}
	}
	slices.SortFunc(pairs, func(a, b [2]string) int {
		if c := strings.Compare(a[0], b[0]); c != 0 {
			return c
		}
		return strings.Compare(a[1], b[1])
	})
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p[0] + "=" + p[1]
	}
	return strings.Join(out, "&")
}

// URIEncode percent-encodes every byte but the unreserved ones, and slashes
// when keepSlash is false.
func URIEncode(s string, keepSlash bool) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == '~' || c == '/' && keepSlash {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&15])
	}
	return b.String()
}

func HexSHA256(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func hmacSHA256(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}
