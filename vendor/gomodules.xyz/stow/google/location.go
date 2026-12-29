package google

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"cloud.google.com/go/storage"
	"google.golang.org/api/iterator"

	"gomodules.xyz/stow"
)

// A Location contains a client + the configurations used to create the client.
type Location struct {
	config stow.Config
	client *storage.Client
}

// Service returns the underlying Google Cloud Storage client.
func (l *Location) Service() *storage.Client {
	return l.client
}

// Close simply satisfies the Location interface. There's nothing that
// needs to be done in order to satisfy the interface.
func (l *Location) Close() error {
	return nil // nothing to close
}

// CreateContainer creates a new container, in this case a bucket.
func (l *Location) CreateContainer(containerName string) (stow.Container, error) {
	projId, _ := l.config.Config(ConfigProjectId)
	// Create a bucket.
	if err := l.client.Bucket(containerName).Create(context.Background(), projId, nil); err != nil {
		return nil, err
	}

	newContainer := &Container{
		name:   containerName,
		client: l.client,
	}

	return newContainer, nil
}

// Containers returns a slice of the Container interface, a cursor, and an error.
func (l *Location) Containers(prefix string, cursor string, count int) ([]stow.Container, string, error) {
	projId, _ := l.config.Config(ConfigProjectId)

	// List buckets using pagination
	it := l.client.Buckets(context.Background(), projId)
	if prefix != "" {
		it.Prefix = prefix
	}

	var buckets []*storage.BucketAttrs
	next, err := iterator.NewPager(it, pageSize(count), cursor).NextPage(&buckets)
	if err != nil {
		return nil, "", err
	}

	containers := make([]stow.Container, len(buckets))
	for i, b := range buckets {
		containers[i] = &Container{
			name:   b.Name,
			client: l.client,
		}
	}

	return containers, next, nil
}

// Container retrieves a stow.Container based on its name which must be
// exact.
func (l *Location) Container(id string) (stow.Container, error) {
	if _, err := l.client.Bucket(id).Attrs(context.Background()); err != nil {
		return nil, stow.ErrNotFound
	}

	c := &Container{
		name:   id,
		client: l.client,
	}

	return c, nil
}

// RemoveContainer removes a container simply by name.
func (l *Location) RemoveContainer(id string) error {
	return l.client.Bucket(id).Delete(context.Background())
}

// ItemByURL retrieves a stow.Item by parsing the URL, in this
// case an item is an object.
func (l *Location) ItemByURL(url *url.URL) (stow.Item, error) {
	if url.Scheme != Kind {
		return nil, errors.New("not valid google storage URL")
	}

	// /download/storage/v1/b/stowtesttoudhratik/o/a_first%2Fthe%20item
	pieces := strings.SplitN(url.Path, "/", 8)
	if len(pieces) < 8 {
		return nil, stow.ErrNotFound
	}

	c, err := l.Container(pieces[5])
	if err != nil {
		return nil, stow.ErrNotFound
	}

	i, err := c.Item(pieces[7])
	if err != nil {
		return nil, stow.ErrNotFound
	}

	return i, nil
}
