package bodies

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Signer implements AWS Signature Version 4 for the handful of S3 requests this
// service makes. It is deliberately small: an S3 SDK would add tens of
// megabytes and three dependency trees to sign four verbs.
//
// It signs the payload too (not UNSIGNED-PAYLOAD), so a proxy that rewrites a
// body invalidates the request instead of being trusted.
type Signer struct {
	AccessKey string
	SecretKey string
	Region    string
	Now       func() time.Time
}

const (
	algorithm     = "AWS4-HMAC-SHA256"
	emptySHA256   = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	amzDateFormat = "20060102T150405Z"
	shortDate     = "20060102"
)

// Sign adds the headers S3 requires. body is the exact payload that will be
// sent; nil means an empty body.
func (s *Signer) Sign(request *http.Request, body []byte) {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	stamp := now().UTC()
	amzDate := stamp.Format(amzDateFormat)
	dateStamp := stamp.Format(shortDate)

	payloadHash := sha256Hex(body)
	request.Header.Set("x-amz-content-sha256", payloadHash)
	request.Header.Set("x-amz-date", amzDate)

	canonicalHeaders := "host:" + request.URL.Host + "\n" +
		"x-amz-content-sha256:" + payloadHash + "\n" +
		"x-amz-date:" + amzDate + "\n"
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"

	canonicalRequest := strings.Join([]string{
		request.Method,
		canonicalURI(request.URL),
		canonicalQuery(request.URL),
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	signature := signature(s.SecretKey, s.Region, "s3", dateStamp, amzDate, canonicalRequest)
	credential := s.AccessKey + "/" + dateStamp + "/" + s.Region + "/s3/aws4_request"
	request.Header.Set("Authorization", algorithm+" Credential="+credential+
		", SignedHeaders="+signedHeaders+", Signature="+signature)
}

// signature returns the hex signature for a canonical request. Exported to the
// package's tests, which run AWS's published SigV4 example through it.
func signature(secretKey, region, service, dateStamp, amzDate, canonicalRequest string) string {
	scope := dateStamp + "/" + region + "/" + service + "/aws4_request"
	stringToSign := algorithm + "\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonicalRequest))
	key := deriveKey(secretKey, dateStamp, region, service)
	return hex.EncodeToString(hmacSHA256(key, stringToSign))
}

func deriveKey(secretKey, dateStamp, region, service string) []byte {
	date := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	regionKey := hmacSHA256(date, region)
	serviceKey := hmacSHA256(regionKey, service)
	return hmacSHA256(serviceKey, "aws4_request")
}

func hmacSHA256(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(value))
	return mac.Sum(nil)
}

func sha256Hex(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

// canonicalURI percent-encodes every segment but keeps the slashes. An S3 key
// with a space or an accent must survive the trip.
func canonicalURI(target *url.URL) string {
	path := target.EscapedPath()
	if path == "" {
		return "/"
	}
	segments := strings.Split(path, "/")
	for i, segment := range segments {
		decoded, err := url.PathUnescape(segment)
		if err != nil {
			decoded = segment
		}
		segments[i] = awsEncode(decoded)
	}
	return strings.Join(segments, "/")
}

func canonicalQuery(target *url.URL) string {
	values := target.Query()
	if len(values) == 0 {
		return ""
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		for _, value := range values[key] {
			parts = append(parts, awsEncode(key)+"="+awsEncode(value))
		}
	}
	return strings.Join(parts, "&")
}

// awsEncode follows the SigV4 rule: unreserved characters pass through, a slash
// is encoded when it is part of a value, and everything else is %XX uppercase.
func awsEncode(value string) string {
	var builder strings.Builder
	for _, b := range []byte(value) {
		switch {
		case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= '0' && b <= '9',
			b == '-', b == '_', b == '.', b == '~':
			builder.WriteByte(b)
		default:
			builder.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{b})))
		}
	}
	return builder.String()
}

// emptyPayloadHash is the digest of zero bytes; kept named so a HEAD request's
// intent is obvious.
const emptyPayloadHash = emptySHA256
