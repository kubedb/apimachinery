package s3

import (
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/pkg/errors"
)

// awsHost matches the host of an AWS S3 URL: s3.amazonaws.com,
// s3-<region>.amazonaws.com, s3.<region>.amazonaws.com or
// s3.dualstack.<region>.amazonaws.com, optionally preceded by "<bucket>."
// (virtual-host style).
var awsHost = regexp.MustCompile(`^(?:(.+)\.)?s3(?:-[a-z0-9-]+|(?:\.dualstack)?\.[a-z0-9-]+)?\.amazonaws\.com(?:\.cn)?$`)

// parseItemURL returns the bucket and key named by u. endpoint is the custom
// endpoint including its scheme, or empty for AWS. Accepted forms:
//
//   - s3://<bucket>/<key>
//   - the value of item.URL(), for a custom endpoint a url.URL without a host
//     and with <bucket>/<key> as path, for AWS one with an https URL as path
//   - http(s) URLs of the custom endpoint (or AWS), in path style or virtual-host
//     style
//   - s3://<host>:<port>/<bucket>/<key> naming the custom endpoint
func parseItemURL(u *url.URL, endpoint string) (bucket, key string, err error) {
	var ep *url.URL
	if endpoint != "" {
		if ep, err = url.Parse(endpoint); err != nil {
			return "", "", errors.Wrapf(err, "parsing endpoint %q", endpoint)
		}
	}

	switch u.Scheme {
	case "http", "https":
		bucket, key, err = parseHTTPURL(u.Scheme, u.Host, u.Path, ep)
	default:
		// item.URL() puts a whole https URL into the path on AWS. After a round
		// trip through a string, "https:" is the host and the rest the path.
		embedded := u.Path
		if u.Host != "" {
			embedded = u.Host + u.Path
		}
		if rest, ok := strings.CutPrefix(embedded, "https://"); ok && ep == nil {
			// The key is not escaped here, so it must not go through url.Parse.
			host, path, _ := strings.Cut(rest, "/")
			bucket, key, err = parseHTTPURL("https", host, "/"+path, nil)
			break
		}
		switch {
		case u.Host == "":
			bucket, key, _ = strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
		// A bucket name has no colon, so this cannot be <bucket>.
		case ep != nil && strings.Contains(u.Host, ":") && strings.EqualFold(u.Host, ep.Host):
			bucket, key, err = parseHTTPURL(ep.Scheme, u.Host, u.Path, ep)
		default:
			bucket, key = u.Host, strings.TrimPrefix(u.Path, "/")
		}
	}
	if err != nil {
		return "", "", err
	}
	if bucket == "" || key == "" {
		return "", "", errors.Errorf("no bucket and key in URL %q", u.String())
	}
	return bucket, key, nil
}

// parseHTTPURL splits an http(s) URL of the endpoint ep, or of AWS if ep is nil.
func parseHTTPURL(scheme, host, path string, ep *url.URL) (bucket, key string, err error) {
	if ep == nil {
		m := awsHost.FindStringSubmatch(strings.ToLower(host))
		if m == nil {
			return "", "", errors.Errorf("%q is not an AWS S3 host", host)
		}
		bucket = m[1]
	} else {
		name, port := splitHostPort(scheme, host)
		epName, epPort := splitHostPort(ep.Scheme, ep.Host)
		if prefix, ok := strings.CutSuffix(name, "."+epName); ok {
			bucket = prefix
		} else if name != epName {
			port = ""
		}
		if port != epPort {
			return "", "", errors.Errorf("host %q does not match the endpoint %q", host, ep.Host)
		}
		// the endpoint may be served below a path, e.g. behind a proxy
		if base := strings.TrimSuffix(ep.Path, "/"); base != "" {
			rest, ok := strings.CutPrefix(path, base+"/")
			if !ok {
				return "", "", errors.Errorf("path %q is not below the endpoint path %q", path, base)
			}
			path = rest
		}
	}

	path = strings.TrimPrefix(path, "/")
	if bucket != "" {
		return bucket, path, nil
	}
	bucket, key, _ = strings.Cut(path, "/")
	return bucket, key, nil
}

// splitHostPort returns the lower case host name and the port, filling in the
// default port of the scheme.
func splitHostPort(scheme, hostport string) (string, string) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = strings.Trim(hostport, "[]"), ""
	}
	if port == "" {
		port = "443"
		if scheme == "http" {
			port = "80"
		}
	}
	return strings.ToLower(host), port
}
