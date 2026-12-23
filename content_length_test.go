package objstore

import (
	"errors"
	"net/http"
	"net/url"
	"sync"
	"testing"
)

func signedPut(t *testing.T, opts ...SignedURLOption) (string, error) {
	t.Helper()
	store := NewMemoryStorage().WithBaseURL("https://api.example.com/files").WithSigningSecret("secret")
	return store.SignedURL(t.Context(), "a.jpg", append([]SignedURLOption{WithMethod(http.MethodPut)}, opts...)...)
}

func editQuery(t *testing.T, raw string, edit func(url.Values)) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	edit(q)
	u.RawQuery = q.Encode()
	return u.String()
}

func TestSignedContentLength(t *testing.T) {
	signed, err := signedPut(t, WithSignedContentType("image/jpeg"), WithSignedContentLength(1024))
	if err != nil {
		t.Fatal(err)
	}
	req, err := VerifySignedURL(signed, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if req.ContentLength != 1024 {
		t.Errorf("ContentLength = %d, want 1024", req.ContentLength)
	}

	tampered := map[string]func(url.Values){
		"raised":    func(q url.Values) { q.Set(signParamContentLength, "999999") },
		"removed":   func(q url.Values) { q.Del(signParamContentLength) },
		"zeroed":    func(q url.Values) { q.Set(signParamContentLength, "0") },
		"malformed": func(q url.Values) { q.Set(signParamContentLength, "x") },
		// Same canonical string as the signed one, with the limit gone.
		"folded into content type": func(q url.Values) {
			q.Del(signParamContentLength)
			q.Set(signParamContentType, "image/jpeg\n1024")
		},
	}
	for name, edit := range tampered {
		t.Run(name, func(t *testing.T) {
			if _, err := VerifySignedURL(editQuery(t, signed, edit), "secret"); !errors.Is(err, ErrSignatureInvalid) {
				t.Errorf("error = %v, want ErrSignatureInvalid", err)
			}
		})
	}
}

func TestSignedContentLength_RejectsNonPositive(t *testing.T) {
	for _, n := range []int64{0, -1} {
		if got, err := signedPut(t, WithSignedContentLength(n)); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("n=%d: url=%q error=%v, want ErrInvalidConfig", n, got, err)
		}
	}
}

func TestSignedContentLength_IgnoredForGet(t *testing.T) {
	store := NewMemoryStorage().WithBaseURL("https://api.example.com").WithSigningSecret("secret")
	signed, err := store.SignedURL(t.Context(), "a.jpg", WithSignedContentLength(10))
	if err != nil {
		t.Fatal(err)
	}
	req, err := VerifySignedURL(signed, "secret")
	if err != nil || req.ContentLength != 0 {
		t.Errorf("req = %+v, error = %v", req, err)
	}
}

// A URL without a size limit must keep the signature earlier releases produced,
// so URLs already handed out survive an upgrade.
func TestSign_UnchangedWithoutContentLength(t *testing.T) {
	// HMAC-SHA256("secret", "PUT\n/a.jpg\n1700000000\nimage/jpeg")
	const want = "54e9b32dc67766e9ddac12f1194c94ed7293266145210b9308fca0174bd8b409"
	if got := sign("secret", http.MethodPut, "/a.jpg", 1700000000, "image/jpeg", 0); got != want {
		t.Errorf("sign = %s, want %s", got, want)
	}
}

// The issuer must not hand out a URL its own verifier would refuse.
func TestSignedURL_RejectsNewlines(t *testing.T) {
	store := NewMemoryStorage().WithBaseURL("https://api.example.com").WithSigningSecret("secret")
	if got, err := store.SignedURL(t.Context(), "a\nb.txt"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("path: url=%q error=%v, want ErrInvalidPath", got, err)
	}
	got, err := store.SignedURL(t.Context(), "a.txt",
		WithMethod(http.MethodPut), WithSignedContentType("text/plain\nx"))
	if !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("content type: url=%q error=%v, want ErrInvalidConfig", got, err)
	}
}

// Signing parameters already on the base URL must not leak into the result.
func TestSignedURL_DropsInheritedSigningParams(t *testing.T) {
	store := NewMemoryStorage().
		WithBaseURL("https://api.example.com?X-Obj-Content-Length=5&X-Obj-Content-Type=a%2Fb&tenant=1").
		WithSigningSecret("secret")
	signed, err := store.SignedURL(t.Context(), "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	req, err := VerifySignedURL(signed, "secret")
	if err != nil {
		t.Fatalf("verify %s: %v", signed, err)
	}
	if req.ContentLength != 0 || req.ContentType != "" {
		t.Errorf("req = %+v", req)
	}
}

// One option value may be shared by concurrent calls; run with -race.
func TestSignedContentLength_OptionIsSafeToShare(t *testing.T) {
	opt := WithSignedContentLength(0)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { ApplySignedURLOptions([]SignedURLOption{opt}) })
	}
	wg.Wait()
}
