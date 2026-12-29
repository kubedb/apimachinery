/*
Copyright (c) 2013 Damien Le Berrigaud and Nick Wade

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in
all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
THE SOFTWARE.
*/

package s3

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

var s3ParamsToSign = map[string]bool{
	"acl":                          true,
	"location":                     true,
	"logging":                      true,
	"notification":                 true,
	"partNumber":                   true,
	"policy":                       true,
	"requestPayment":               true,
	"torrent":                      true,
	"uploadId":                     true,
	"uploads":                      true,
	"versionId":                    true,
	"versioning":                   true,
	"versions":                     true,
	"response-content-type":        true,
	"response-content-language":    true,
	"response-expires":             true,
	"response-cache-control":       true,
	"response-content-disposition": true,
	"response-content-encoding":    true,
	"website":                      true,
	"delete":                       true,
}

// v2Signer signs requests with AWS signature version 2. It is plugged into the
// client in place of the SDK's v4 signer (s3.Options.HTTPSignerV4), so it sees
// the final request: endpoint resolved, body serialized, headers complete.
// Anonymous requests never reach it, the SDK skips signing for
// aws.AnonymousCredentials.
type v2Signer struct{}

var _ interface {
	SignHTTP(ctx context.Context, credentials aws.Credentials, r *http.Request, payloadHash string, service string, region string, signingTime time.Time, optFns ...func(options *v4.SignerOptions)) error
} = v2Signer{}

// SignHTTP signs r in place. payloadHash, service and region are v4 concepts
// and are ignored.
func (v2Signer) SignHTTP(_ context.Context, creds aws.Credentials, r *http.Request, _ string, _ string, _ string, signingTime time.Time, _ ...func(options *v4.SignerOptions)) error {
	var (
		md5, ctype, date, xamz string
		xamzDate               bool
		sarray                 []string
	)

	r.Header.Set("X-Amz-Date", signingTime.In(time.UTC).Format(time.RFC1123))

	for k, v := range r.Header {
		k = strings.ToLower(k)
		switch k {
		case "content-md5":
			md5 = v[0]
		case "content-type":
			ctype = v[0]
		case "date":
			if !xamzDate {
				date = v[0]
			}
		default:
			if strings.HasPrefix(k, "x-amz-") {
				sarray = append(sarray, k+":"+strings.Join(v, ","))
				if k == "x-amz-date" {
					xamzDate = true
					date = ""
				}
			}
		}
	}
	if len(sarray) > 0 {
		sort.Strings(sarray)
		xamz = strings.Join(sarray, "\n") + "\n"
	}

	// The resource is signed exactly as it is sent on the wire (escaped).
	canonicalPath := r.URL.EscapedPath()
	if canonicalPath == "" {
		canonicalPath = "/"
	}

	sarray = sarray[:0]
	for k, v := range r.URL.Query() {
		if s3ParamsToSign[k] {
			for _, vi := range v {
				if vi == "" {
					sarray = append(sarray, k)
				} else {
					sarray = append(sarray, k+"="+vi)
				}
			}
		}
	}
	if len(sarray) > 0 {
		sort.Strings(sarray)
		canonicalPath = canonicalPath + "?" + strings.Join(sarray, "&")
	}

	stringToSign := strings.Join([]string{
		r.Method,
		md5,
		ctype,
		date,
		xamz + canonicalPath,
	}, "\n")
	hash := hmac.New(sha1.New, []byte(creds.SecretAccessKey))
	hash.Write([]byte(stringToSign))
	signature := base64.StdEncoding.EncodeToString(hash.Sum(nil))

	r.Header.Set("Authorization", "AWS "+creds.AccessKeyID+":"+signature)
	return nil
}
