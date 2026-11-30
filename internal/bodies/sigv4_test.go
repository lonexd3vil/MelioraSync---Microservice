package bodies

import (
	"net/http"
	"net/url"
	"testing"
	"time"
)

// TestAWSPublishedSignature runs the "get-vanilla" case from AWS's SigV4 test
// suite. The expected value is published, which is the only way to prove a
// hand-written signer is right without a live bucket.
func TestAWSPublishedSignature(t *testing.T) {
	const (
		secretKey = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
		region    = "us-east-1"
		service   = "service"
		amzDate   = "20150830T123600Z"
		dateStamp = "20150830"
		// Empty payload hash and the canonical headers of a GET with no body.
		payloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	)
	canonicalRequest := "GET\n" +
		"/\n" +
		"\n" +
		"host:example.amazonaws.com\n" +
		"x-amz-date:" + amzDate + "\n" +
		"\n" +
		"host;x-amz-date\n" +
		payloadHash

	got := signature(secretKey, region, service, dateStamp, amzDate, canonicalRequest)
	const want = "5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got != want {
		t.Fatalf("signature mismatch\n got %s\nwant %s", got, want)
	}
}

func TestSignWritesTheS3Headers(t *testing.T) {
	signer := &Signer{
		AccessKey: "AKIDEXAMPLE",
		SecretKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
		Region:    "auto",
		Now:       func() time.Time { return time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC) },
	}
	target, err := url.Parse("https://account.r2.cloudflarestorage.com/bucket/some%20key")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	request := &http.Request{Method: http.MethodPut, URL: target, Header: http.Header{}}
	signer.Sign(request, []byte("body"))

	if request.Header.Get("x-amz-date") != "20150830T123600Z" {
		t.Fatalf("x-amz-date %q", request.Header.Get("x-amz-date"))
	}
	if request.Header.Get("x-amz-content-sha256") == "" {
		t.Fatal("missing payload hash")
	}
	auth := request.Header.Get("Authorization")
	if want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/auto/s3/aws4_request"; len(auth) < len(want) || auth[:len(want)] != want {
		t.Fatalf("Authorization %q", auth)
	}
}

func TestCanonicalURIKeepsSlashesAndEscapesSpaces(t *testing.T) {
	target, err := url.Parse("https://example.com/bucket/a%20b/c+d")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := canonicalURI(target); got != "/bucket/a%20b/c%2Bd" {
		t.Fatalf("canonical uri %q", got)
	}
}
