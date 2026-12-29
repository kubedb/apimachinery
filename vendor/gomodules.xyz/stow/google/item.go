package google

import (
	"context"
	"io"
	"net/url"
	"time"

	"cloud.google.com/go/storage"

	"gomodules.xyz/stow"
)

var (
	_ stow.Item       = (*Item)(nil)
	_ stow.ItemRanger = (*Item)(nil)
)

type Item struct {
	container    *Container      // Container information is required by a few methods.
	client       *storage.Client // A client is needed to make requests.
	name         string
	hash         string
	etag         string
	size         int64
	url          *url.URL
	lastModified time.Time
	metadata     map[string]interface{}
	object       *storage.ObjectAttrs
}

// ID returns a string value that represents the name of a file.
func (i *Item) ID() string {
	return i.name
}

// Name returns a string value that represents the name of the file.
func (i *Item) Name() string {
	return i.name
}

// Size returns the size of an item in bytes.
func (i *Item) Size() (int64, error) {
	return i.size, nil
}

// URL returns a url which follows the predefined format
func (i *Item) URL() *url.URL {
	return i.url
}

// Open returns an io.ReadCloser to the object. Useful for downloading/streaming the object.
func (i *Item) Open() (io.ReadCloser, error) {
	r, err := i.client.Bucket(i.container.name).Object(i.name).NewReader(context.Background())
	if err != nil {
		return nil, err
	}
	return r, nil
}

// OpenRange opens the item for reading starting at byte start and ending
// at byte end (inclusive).
func (i *Item) OpenRange(start, end uint64) (io.ReadCloser, error) {
	r, err := i.client.Bucket(i.container.name).Object(i.name).NewRangeReader(context.Background(), int64(start), int64(end-start+1))
	if err != nil {
		return nil, err
	}
	return r, nil
}

// LastMod returns the last modified date of the item.
func (i *Item) LastMod() (time.Time, error) {
	return i.lastModified, nil
}

// Metadata returns a nil map and no error.
// TODO: Implement this.
func (i *Item) Metadata() (map[string]interface{}, error) {
	return i.metadata, nil
}

// ETag returns the ETag value
func (i *Item) ETag() (string, error) {
	return i.etag, nil
}

// StorageObject returns the attributes of the Google Storage Object
func (i *Item) StorageObject() *storage.ObjectAttrs {
	return i.object
}

// prepUrl takes a MediaLink string and returns a url
func prepUrl(str string) (*url.URL, error) {
	u, err := url.Parse(str)
	if err != nil {
		return nil, err
	}
	u.Scheme = "google"

	// Discard the query string
	u.RawQuery = ""
	return u, nil
}
