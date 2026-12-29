package google

import (
	"context"
	"encoding/base64"
	"io"

	"cloud.google.com/go/storage"
	"github.com/pkg/errors"
	"google.golang.org/api/iterator"

	"gomodules.xyz/stow"
)

type Container struct {
	// Name is needed to retrieve items.
	name string

	// Client is responsible for performing the requests.
	client *storage.Client
}

// ID returns a string value which represents the name of the container.
func (c *Container) ID() string {
	return c.name
}

// Name returns a string value which represents the name of the container.
func (c *Container) Name() string {
	return c.name
}

// Bucket returns the attributes of the bucket behind the container.
func (c *Container) Bucket() (*storage.BucketAttrs, error) {
	return c.client.Bucket(c.name).Attrs(context.Background())
}

// Item returns a stow.Item instance of a container based on the
// name of the container
func (c *Container) Item(id string) (stow.Item, error) {
	res, err := c.client.Bucket(c.name).Object(id).Attrs(context.Background())
	if err != nil {
		return nil, stow.ErrNotFound
	}

	return c.newItem(id, res.Size, res)
}

func (c *Container) Browse(prefix string, delimiter string, cursor string, count int) (*stow.ItemPage, error) {
	// List all objects in a bucket using pagination
	q := &storage.Query{Delimiter: delimiter}
	if prefix != "" {
		q.Prefix = prefix
	}
	it := c.client.Bucket(c.name).Objects(context.Background(), q)

	var objects []*storage.ObjectAttrs
	next, err := iterator.NewPager(it, pageSize(count), cursor).NextPage(&objects)
	if err != nil {
		return nil, err
	}

	// A "directory" entry of a delimited listing comes back as an attrs with
	// only Prefix set, it is not an item.
	var prefixes []string
	containerItems := make([]stow.Item, 0, len(objects))
	for _, o := range objects {
		if o.Prefix != "" {
			prefixes = append(prefixes, o.Prefix)
			continue
		}
		it, err := c.newItem(o.Name, o.Size, o)
		if err != nil {
			return nil, err
		}
		containerItems = append(containerItems, it)
	}
	if prefixes == nil {
		prefixes = []string{}
	}

	return &stow.ItemPage{Prefixes: prefixes, Items: containerItems, Cursor: next}, nil
}

// pageSize maps a count of zero or less to the service's default page size,
// iterator.NewPager panics on it.
func pageSize(count int) int {
	if count <= 0 {
		return 1000
	}
	return count
}

// Items retrieves a list of items that are prepended with
// the prefix argument. The 'cursor' variable facilitates pagination.
func (c *Container) Items(prefix, cursor string, count int) ([]stow.Item, string, error) {
	page, err := c.Browse(prefix, "", cursor, count)
	if err != nil {
		return nil, "", err
	}
	return page.Items, page.Cursor, err
}

func (c *Container) RemoveItem(id string) error {
	return c.client.Bucket(c.name).Object(id).Delete(context.Background())
}

// Put sends a request to upload content to the container. The arguments
// received are the name of the item, a reader representing the
// content, and the size of the file.
func (c *Container) Put(name string, r io.Reader, size int64, metadata map[string]interface{}) (stow.Item, error) {
	mdPrepped, err := prepMetadata(metadata)
	if err != nil {
		return nil, err
	}

	// Close commits whatever has been written, so the only way to abandon a
	// failed upload is to cancel the writer's context.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := c.client.Bucket(c.name).Object(name).NewWriter(ctx)
	w.Metadata = mdPrepped
	if _, err := io.Copy(w, r); err != nil {
		cancel()
		_ = w.Close()
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}

	return c.newItem(name, size, w.Attrs())
}

// newItem turns object attributes into an item. size is passed separately
// because Put has always reported the size the caller announced.
func (c *Container) newItem(name string, size int64, o *storage.ObjectAttrs) (*Item, error) {
	u, err := prepUrl(o.MediaLink)
	if err != nil {
		return nil, err
	}

	mdParsed, err := parseMetadata(o.Metadata)
	if err != nil {
		return nil, err
	}

	return &Item{
		container:    c,
		client:       c.client,
		name:         name,
		hash:         base64.StdEncoding.EncodeToString(o.MD5),
		etag:         o.Etag,
		size:         size,
		url:          u,
		lastModified: o.Updated,
		metadata:     mdParsed,
		object:       o,
	}, nil
}

func parseMetadata(metadataParsed map[string]string) (map[string]interface{}, error) {
	metadataParsedMap := make(map[string]interface{}, len(metadataParsed))
	for key, value := range metadataParsed {
		metadataParsedMap[key] = value
	}
	return metadataParsedMap, nil
}

func prepMetadata(metadataParsed map[string]interface{}) (map[string]string, error) {
	returnMap := make(map[string]string, len(metadataParsed))
	for key, value := range metadataParsed {
		str, ok := value.(string)
		if !ok {
			return nil, errors.Errorf(`value of key '%s' in metadata must be of type string`, key)
		}
		returnMap[key] = str
	}
	return returnMap, nil
}

func (c *Container) HasWriteAccess() error {
	_, err := c.client.Bucket(c.name).IAM().TestPermissions(context.Background(), []string{
		"storage.objects.create",
		"storage.objects.delete",
		"storage.objects.get",
		"storage.objects.update",
	})
	return err
}
