package objstore

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Signed-URL query parameters carried on URLs produced by the local and memory
// backends. They are namespaced so they don't collide with an application's own
// query parameters.
const (
	signParamExpires     = "X-Obj-Expires"      // expiry as Unix seconds
	signParamMethod      = "X-Obj-Method"       // HTTP method the URL authorizes
	signParamContentType = "X-Obj-Content-Type" // required Content-Type for PUT, if set
	signParamSignature   = "X-Obj-Signature"    // hex HMAC-SHA256 of the canonical string

	signParamContentLength = "X-Obj-Content-Length" // required body size for PUT, if set
)

// SignedRequest is the verified content of a signed URL: what operation it
// authorizes, on which object path, until when. Returned by VerifySignedURL.
type SignedRequest struct {
	Path        string    // URL path the signature covers (includes any BaseURL path prefix)
	Method      string    // authorized HTTP method (GET, PUT, …)
	ContentType string    // Content-Type the upload must use, empty if unconstrained
	Expires     time.Time // instant after which the URL is invalid
	// ContentLength is the exact size the upload body must have, zero if
	// unconstrained. The handler has to enforce it.
	ContentLength int64
}

// buildSignedURL produces an HMAC-signed URL for objectPath under baseURL,
// authorizing method until expires (with an optional required content type and
// body size for uploads). The local and memory backends use it; cloud backends delegate to
// their provider's native presigning instead.
func buildSignedURL(baseURL, objectPath, secret string, o *SignedURLOptions) (string, error) {
	method, contentType, expires := o.Method, o.ContentType, time.Now().Add(o.Expires)
	var contentLength int64
	if method == http.MethodPut {
		if o.ContentLength < 0 {
			return "", fmt.Errorf("%w: signed content length must be positive", ErrInvalidConfig)
		}
		contentLength = o.ContentLength
	}

	u, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("%w: invalid base URL: %w", ErrInvalidConfig, err)
	}
	u.Path = strings.TrimSuffix(u.Path, "/") + "/" + strings.TrimPrefix(objectPath, "/")
	// VerifySignedURL rejects newlines, so don't issue a URL it would refuse.
	if strings.Contains(u.Path, "\n") {
		return "", fmt.Errorf("%w: newline in signed URL path", ErrInvalidPath)
	}
	if strings.Contains(method+contentType, "\n") {
		return "", fmt.Errorf("%w: newline in signed method or content type", ErrInvalidConfig)
	}

	q := u.Query()
	// Drop optional parameters inherited from the base URL: the signature below
	// covers only the values set for this call.
	q.Del(signParamContentType)
	q.Del(signParamContentLength)
	q.Set(signParamExpires, strconv.FormatInt(expires.Unix(), 10))
	q.Set(signParamMethod, method)
	if contentType != "" {
		q.Set(signParamContentType, contentType)
	}
	if contentLength > 0 {
		q.Set(signParamContentLength, strconv.FormatInt(contentLength, 10))
	}
	q.Set(signParamSignature, sign(secret, method, u.Path, expires.Unix(), contentType, contentLength))
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// VerifySignedURL validates a URL produced by buildSignedURL against secret and
// returns what it authorizes. It returns ErrSignatureInvalid if the signature is
// missing, malformed, or does not match, and ErrSignatureExpired if the URL has
// expired. Applications call this from the HTTP handler that serves local/memory
// signed URLs; cloud backends do not use it (the provider verifies natively).
func VerifySignedURL(rawURL, secret string) (*SignedRequest, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSignatureInvalid, err)
	}
	q := u.Query()

	got := q.Get(signParamSignature)
	if got == "" {
		return nil, fmt.Errorf("%w: missing signature", ErrSignatureInvalid)
	}
	expiresRaw := q.Get(signParamExpires)
	if expiresRaw == "" {
		return nil, fmt.Errorf("%w: missing expiry", ErrSignatureInvalid)
	}
	expiresUnix, err := strconv.ParseInt(expiresRaw, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed expiry", ErrSignatureInvalid)
	}
	method := q.Get(signParamMethod)
	contentType := q.Get(signParamContentType)

	var contentLength int64
	if raw := q.Get(signParamContentLength); raw != "" {
		contentLength, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || contentLength <= 0 {
			return nil, fmt.Errorf("%w: malformed content length", ErrSignatureInvalid)
		}
	}
	// A newline would let one field absorb the next in the canonical string,
	// for example folding the content length into the content type to drop it.
	if strings.Contains(method+u.Path+contentType, "\n") {
		return nil, fmt.Errorf("%w: malformed field", ErrSignatureInvalid)
	}

	want := sign(secret, method, u.Path, expiresUnix, contentType, contentLength)
	if !hmac.Equal([]byte(got), []byte(want)) {
		return nil, ErrSignatureInvalid
	}
	if time.Now().After(time.Unix(expiresUnix, 0)) {
		return nil, ErrSignatureExpired
	}
	return &SignedRequest{
		Path:          u.Path,
		Method:        method,
		ContentType:   contentType,
		Expires:       time.Unix(expiresUnix, 0),
		ContentLength: contentLength,
	}, nil
}

// sign computes the hex HMAC-SHA256 over the canonical fields. The newline-joined
// layout is unambiguous because VerifySignedURL rejects newlines in the fields.
// contentLength is appended only when set, so URLs without one keep the
// signature format of earlier releases.
func sign(secret, method, path string, expiresUnix int64, contentType string, contentLength int64) string {
	fields := []string{
		method,
		path,
		strconv.FormatInt(expiresUnix, 10),
		contentType,
	}
	if contentLength > 0 {
		fields = append(fields, strconv.FormatInt(contentLength, 10))
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strings.Join(fields, "\n")))
	return hex.EncodeToString(mac.Sum(nil))
}
