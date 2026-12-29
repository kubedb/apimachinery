package s3

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/pkg/errors"

	"gomodules.xyz/stow"
)

// Kind represents the name of the location/storage type.
const Kind = "s3"

var (
	authTypeAccessKey = "accesskey"
	authTypeIAM       = "iam"
)

const (
	// ConfigAuthType is an optional argument that defines whether to use an IAM role or access key based auth
	ConfigAuthType = "auth_type"

	// ConfigAccessKeyID is one key of a pair of AWS credentials.
	ConfigAccessKeyID = "access_key_id"

	// ConfigSecretKey is one key of a pair of AWS credentials.
	ConfigSecretKey = "secret_key"

	// ConfigToken is an optional argument which is required when providing
	// credentials with temporary access.
	// ConfigToken = "token"

	// ConfigRegion represents the region/availability zone of the session.
	ConfigRegion = "region"

	// ConfigEndpoint is optional config value for changing s3 endpoint
	// used for e.g. minio.io
	ConfigEndpoint = "endpoint"

	// ConfigCACertFile is optional config value for providing path to cacert file for custom endpoint like Minio
	// to establish TLS secure connection
	ConfigCACertFile = "cacert_file"

	// ConfigCACertData is optional config value for providing path to cacert data for custom endpoint like Minio
	// to establish TLS secure connection
	ConfigCACertData = "cacert_data"

	// ConfigDisableSSL is optional config value for disabling SSL support on custom endpoints
	// Its default value is "false", to disable SSL set it to "true".
	ConfigDisableSSL = "disable_ssl"

	// ConfigV2Signing is an optional config value for signing requests with the v2 signature.
	// Its default value is "false", to enable set to "true".
	// This feature is useful for s3-compatible blob stores -- ie minio.
	ConfigV2Signing = "v2_signing"
)

func init() {
	validatefn := func(config stow.Config) error {
		authType, ok := config.Config(ConfigAuthType)
		if !ok || authType == "" {
			authType = authTypeAccessKey
		}

		if !(authType == authTypeAccessKey || authType == authTypeIAM) {
			return errors.New("invalid auth_type")
		}

		if authType == authTypeAccessKey {
			_, ok := config.Config(ConfigAccessKeyID)
			if !ok {
				return errors.New("missing Access Key ID")
			}

			_, ok = config.Config(ConfigSecretKey)
			if !ok {
				return errors.New("missing Secret Key")
			}
		}
		return nil
	}
	makefn := func(config stow.Config) (stow.Location, error) {

		authType, ok := config.Config(ConfigAuthType)
		if !ok || authType == "" {
			authType = authTypeAccessKey
		}

		if !(authType == authTypeAccessKey || authType == authTypeIAM) {
			return nil, errors.New("invalid auth_type")
		}

		if authType == authTypeAccessKey {
			_, ok := config.Config(ConfigAccessKeyID)
			if !ok {
				return nil, errors.New("missing Access Key ID")
			}

			_, ok = config.Config(ConfigSecretKey)
			if !ok {
				return nil, errors.New("missing Secret Key")
			}
		}

		// Create a new client (s3 session)
		client, endpoint, err := newS3Client(config, "")
		if err != nil {
			return nil, err
		}

		// Create a location with given config and client (s3 session).
		loc := &location{
			config:         config,
			client:         client,
			customEndpoint: endpoint,
		}

		return loc, nil
	}

	kindfn := func(u *url.URL) bool {
		return u.Scheme == Kind
	}

	stow.Register(Kind, makefn, kindfn, validatefn)
}

// maxAttempts mirrors the aws-sdk-go v1 service default of 3 retries (4 attempts in total).
const maxAttempts = 4

// Attempts to create a client based on the information given.
func newS3Client(config stow.Config, region string) (client *s3.Client, endpoint string, err error) {
	authType, _ := config.Config(ConfigAuthType)
	accessKeyID, _ := config.Config(ConfigAccessKeyID)
	secretKey, _ := config.Config(ConfigSecretKey)
	//	token, _ := config.Config(ConfigToken)

	if authType == "" {
		authType = authTypeAccessKey
	}

	// Every client gets its own http.Client, so that a transport (CA pool,
	// connection pool) is never shared between services.
	httpClient := new(http.Client)

	if region == "" {
		region, _ = config.Config(ConfigRegion)
	}
	if region == "" {
		region = "us-east-1"
	}

	loadOpts := []func(*awsconfig.LoadOptions) error{
		awsconfig.WithHTTPClient(httpClient),
		awsconfig.WithRegion(region),
		awsconfig.WithRetryMaxAttempts(maxAttempts),
	}
	if authType == authTypeAccessKey {
		loadOpts = append(loadOpts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(accessKeyID, secretKey, "")))
	}

	endpoint, endpointSet := config.Config(ConfigEndpoint)

	disableSSL := false
	if v, ok := config.Config(ConfigDisableSSL); ok && v == "true" {
		disableSSL = true
	}

	cacertData, ok := config.Config(ConfigCACertData)
	if ok {
		httpClient.Transport, err = newSecureTransport([]byte(cacertData))
		if err != nil {
			return nil, "", err
		}
	} else {
		cacertFile, ok := config.Config(ConfigCACertFile)
		if ok {
			cacert, err := os.ReadFile(cacertFile)
			if err != nil {
				return nil, "", errors.Errorf("unable to read root certificate: %v", err)
			}
			httpClient.Transport, err = newSecureTransport(cacert)
			if err != nil {
				return nil, "", err
			}
		}
	}

	awsCfg, err := awsconfig.LoadDefaultConfig(context.Background(), loadOpts...)
	if err != nil {
		return nil, "", fmt.Errorf("failed to create S3 session. Reason: %s", err)
	}

	usev2, ok := config.Config(ConfigV2Signing)
	useV2Signing := ok && usev2 == "true"

	s3Client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if endpointSet {
			// aws-sdk-go v1 accepted a bare host:port and picked the scheme from
			// disable_ssl, v2 needs the scheme spelled out.
			o.BaseEndpoint = aws.String(endpointWithScheme(endpoint, disableSSL))
			o.UsePathStyle = true
		}
		if disableSSL {
			o.EndpointOptions.DisableHTTPS = true
		}
		// aws-sdk-go v1 never sent checksums unless an operation demanded them.
		// v2 defaults to CRC32 trailers on every upload, which s3-compatible
		// stores (minio, ceph, ...) commonly reject.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
		if useV2Signing {
			o.HTTPSignerV4 = v2Signer{}
		}
	})

	return s3Client, endpoint, nil
}

// endpointWithScheme adds http:// or https:// to an endpoint that has none,
// like aws-sdk-go v1 did.
func endpointWithScheme(endpoint string, disableSSL bool) string {
	if strings.Contains(endpoint, "://") {
		return endpoint
	}
	if disableSSL {
		return "http://" + endpoint
	}
	return "https://" + endpoint
}

func newSecureTransport(cacert []byte) (http.RoundTripper, error) {
	if len(cacert) == 0 {
		return nil, fmt.Errorf("missing root certificate")
	}

	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig:       &tls.Config{},
	}

	pool := x509.NewCertPool()
	if ok := pool.AppendCertsFromPEM(cacert); !ok {
		return nil, errors.Errorf("cannot parse root certificate from %q", string(cacert))
	}
	tr.TLSClientConfig.RootCAs = pool

	return tr, nil
}
