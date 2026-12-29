package google

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"cloud.google.com/go/storage"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/option"

	"gomodules.xyz/stow"
)

// Kind represents the name of the location/storage type.
const Kind = "google"

const (
	// The service account json blob
	ConfigJSON      = "json"
	ConfigProjectId = "project_id"
	ConfigScopes    = "scopes"
)

func init() {
	validatefn := func(config stow.Config) error {
		_, ok := config.Config(ConfigJSON)
		if !ok {
			return errors.New("missing JSON configuration")
		}

		_, ok = config.Config(ConfigProjectId)
		if !ok {
			return errors.New("missing Project ID")
		}
		return nil
	}
	makefn := func(config stow.Config) (stow.Location, error) {
		_, ok := config.Config(ConfigJSON)
		if !ok {
			return nil, errors.New("missing JSON configuration")
		}

		_, ok = config.Config(ConfigProjectId)
		if !ok {
			return nil, errors.New("missing Project ID")
		}

		// Create a new client
		client, err := newGoogleStorageClient(config)
		if err != nil {
			return nil, err
		}

		// Create a location with given config and client
		loc := &Location{
			config: config,
			client: client,
		}

		return loc, nil
	}

	kindfn := func(u *url.URL) bool {
		return u.Scheme == Kind
	}

	stow.Register(Kind, makefn, kindfn, validatefn)
}

// Attempts to create a client based on the information given.
//
// Credentials are resolved exactly as before (service account JSON through a
// JWT config, otherwise the application default credentials, which includes
// the GCE metadata server) and handed to the client as a token source, so the
// configured scopes stay in force.
func newGoogleStorageClient(config stow.Config) (*storage.Client, error) {
	json, _ := config.Config(ConfigJSON)
	scopes := []string{storage.ScopeReadWrite}
	if s, ok := config.Config(ConfigScopes); ok && s != "" {
		scopes = strings.Split(s, ",")
	}

	var ts oauth2.TokenSource
	if json != "" {
		jwtConf, err := google.JWTConfigFromJSON([]byte(json), scopes...)
		if err != nil {
			return nil, err
		}
		ts = jwtConf.TokenSource(context.Background())
	} else {
		creds, err := google.FindDefaultCredentials(context.Background(), scopes...)
		if err != nil {
			return nil, err
		}
		ts = creds.TokenSource
	}

	return storage.NewClient(context.Background(), option.WithTokenSource(ts))
}
