package azure

import (
	"bytes"
	"context"
	stderrors "errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	azcontainer "github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/google/uuid"
	"github.com/pkg/errors"

	"gomodules.xyz/stow"
)

// The maximum size of an object that can be Put in a single request
const maxPutSize = 256 * 1024 * 1024

type container struct {
	id     string
	client *azblob.Client
}

var _ stow.Container = (*container)(nil)

// properties are the blob attributes stow reports.
type properties struct {
	etag          string
	contentLength int64
	lastModified  time.Time
}

func etagStr(e *azcore.ETag) string {
	if e == nil {
		return ""
	}
	return string(*e)
}

func ptrInt64(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

func ptrTime(v *time.Time) time.Time {
	if v == nil {
		return time.Time{}
	}
	return *v
}

func str(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// blobClient returns a client for one blob of this container.
func (c *container) blobClient(name string) *blob.Client {
	return c.client.ServiceClient().NewContainerClient(c.id).NewBlobClient(name)
}

func (c *container) ID() string {
	return c.id
}

func (c *container) Name() string {
	return c.id
}

// blobURL is the URL of a blob as aws-sdk-for-go v32 spelled it: the blob name
// keeps its slashes, other special characters are escaped.
func (c *container) blobURL(name string) string {
	u, err := url.Parse(c.client.URL())
	if err != nil {
		return ""
	}
	u.Path = strings.TrimSuffix(u.Path, "/") + "/" + c.id + "/" + name
	u.RawPath = ""
	return u.String()
}

func (c *container) Item(id string) (stow.Item, error) {
	res, err := c.blobClient(id).GetProperties(context.Background(), nil)
	if err != nil {
		if bloberror.HasCode(err, bloberror.BlobNotFound) || isNotFound(err) {
			return nil, stow.ErrNotFound
		}
		return nil, err
	}
	item := &item{
		id:        id,
		container: c,
		client:    c.client,
		properties: properties{
			etag:          cleanEtag(etagStr(res.ETag)), // Etags returned from this method include quotes. Strip them.
			contentLength: ptrInt64(res.ContentLength),
			lastModified:  ptrTime(res.LastModified),
		},
	}

	return item, nil
}

func (c *container) Browse(prefix, delimiter, cursor string, count int) (*stow.ItemPage, error) {
	var (
		blobs    []*azcontainer.BlobItem
		blobPref []*azcontainer.BlobPrefix
		next     *string
	)
	marker := (*string)(nil)
	if cursor != "" {
		marker = to.Ptr(cursor)
	}
	var pfx *string
	if prefix != "" {
		pfx = to.Ptr(prefix)
	}
	cc := c.client.ServiceClient().NewContainerClient(c.id)
	if delimiter == "" {
		page, err := cc.NewListBlobsFlatPager(&azcontainer.ListBlobsFlatOptions{
			Prefix: pfx, Marker: marker, MaxResults: maxResults(count),
		}).NextPage(context.Background())
		if err != nil {
			return nil, err
		}
		blobs, next = page.Segment.BlobItems, page.NextMarker
	} else {
		page, err := cc.NewListBlobsHierarchyPager(delimiter, &azcontainer.ListBlobsHierarchyOptions{
			Prefix: pfx, Marker: marker, MaxResults: maxResults(count),
		}).NextPage(context.Background())
		if err != nil {
			return nil, err
		}
		blobs, blobPref, next = page.Segment.BlobItems, page.Segment.BlobPrefixes, page.NextMarker
	}

	prefixes := make([]string, len(blobPref))
	for i, p := range blobPref {
		prefixes[i] = str(p.Name)
	}

	items := make([]stow.Item, len(blobs))
	for i, b := range blobs {
		p := properties{}
		if b.Properties != nil {
			p.etag = cleanEtag(etagStr(b.Properties.ETag)) // Clean Etag just in case.
			p.contentLength = ptrInt64(b.Properties.ContentLength)
			p.lastModified = ptrTime(b.Properties.LastModified)
		}
		items[i] = &item{
			id:         str(b.Name),
			container:  c,
			client:     c.client,
			properties: p,
		}
	}
	return &stow.ItemPage{Prefixes: prefixes, Items: items, Cursor: str(next)}, nil
}

func (c *container) Items(prefix, cursor string, count int) ([]stow.Item, string, error) {
	page, err := c.Browse(prefix, "", cursor, count)
	if err != nil {
		return nil, "", err
	}
	return page.Items, page.Cursor, err
}

func (c *container) Put(name string, r io.Reader, size int64, metadata map[string]interface{}) (stow.Item, error) {
	mdParsed, err := prepMetadata(metadata)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create or update Item, preparing metadata")
	}

	name = strings.Replace(name, " ", "+", -1)

	if size <= 0 || size > maxPutSize {
		// Do a multipart upload
		err := c.multipartUpload(name, r, size)
		if err != nil {
			return nil, errors.Wrap(err, "multipart upload")
		}
	} else {
		_, err = c.client.UploadStream(context.Background(), c.id, name, r, nil)
		if err != nil {
			return nil, errors.Wrap(err, "unable to create or update Item")
		}
	}

	err = c.SetItemMetadata(name, mdParsed)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create or update item, setting Item metadata")
	}

	item := &item{
		id:        name,
		container: c,
		client:    c.client,
		properties: properties{
			lastModified:  time.Now(),
			etag:          "",
			contentLength: size,
		},
	}
	return item, nil
}

func (c *container) SetItemMetadata(itemName string, md map[string]string) error {
	m := make(map[string]*string, len(md))
	for k, v := range md {
		m[k] = to.Ptr(v)
	}
	_, err := c.blobClient(itemName).SetMetadata(context.Background(), m, nil)
	return err
}

func parseMetadata(md map[string]string) (map[string]interface{}, error) {
	rtnMap := make(map[string]interface{}, len(md))
	for key, value := range md {
		rtnMap[key] = value
	}
	return rtnMap, nil
}

func prepMetadata(md map[string]interface{}) (map[string]string, error) {
	rtnMap := make(map[string]string, len(md))
	for key, value := range md {
		str, ok := value.(string)
		if !ok {
			return nil, errors.Errorf(`value of key '%s' in metadata must be of type string`, key)
		}
		rtnMap[key] = str
	}
	return rtnMap, nil
}

func (c *container) RemoveItem(id string) error {
	_, err := c.client.DeleteBlob(context.Background(), c.id, id, nil)
	return err
}

// Remove quotation marks from beginning and end. This includes quotations that
// are escaped. Also removes leading `W/` from prefix for weak Etags.
//
// Based on the Etag spec, the full etag value (<FULL ETAG VALUE>) can include:
// - W/"<ETAG VALUE>"
// - "<ETAG VALUE>"
// - ""
// Source: https://tools.ietf.org/html/rfc7232#section-2.3
//
// Based on HTTP spec, forward slash is a separator and must be enclosed in
// quotes to be used as a valid value. Hence, the returned value may include:
// - "<FULL ETAG VALUE>"
// - \"<FULL ETAG VALUE>\"
// Source: https://www.w3.org/Protocols/rfc2616/rfc2616-sec2.html#sec2.2
//
// This function contains a loop to check for the presence of the three possible
// filler characters and strips them, resulting in only the Etag value.
func cleanEtag(etag string) string {
	for {
		// Check if the filler characters are present
		if strings.HasPrefix(etag, `\"`) {
			etag = strings.Trim(etag, `\"`)

		} else if strings.HasPrefix(etag, `"`) {
			etag = strings.Trim(etag, `"`)

		} else if strings.HasPrefix(etag, `W/`) {
			etag = strings.Replace(etag, `W/`, "", 1)

		} else {

			break
		}
	}

	return etag
}

func (c *container) HasWriteAccess() error {
	r := bytes.NewReader([]byte("CheckBucketAccess"))
	item, err := c.Put(".trash/"+uuid.New().String(), r, r.Size(), nil)
	if err != nil {
		return err
	}
	if err := c.RemoveItem(item.ID()); err != nil {
		return err
	}
	return nil
}

// isNotFound reports whether err is an HTTP 404 from the service.
func isNotFound(err error) bool {
	var re *azcore.ResponseError
	return stderrors.As(err, &re) && re.StatusCode == http.StatusNotFound
}

// maxResults leaves the page size to the service when count is zero or less,
// sending it would be rejected.
func maxResults(count int) *int32 {
	if count <= 0 {
		return nil
	}
	return to.Ptr(int32(count))
}
