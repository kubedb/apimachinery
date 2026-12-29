package azure

import (
	"context"
	"io"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/pkg/errors"

	"gomodules.xyz/stow"
)

type item struct {
	id         string
	container  *container
	client     *azblob.Client
	properties properties
	url        url.URL
	metadata   map[string]interface{}
	infoOnce   sync.Once
	infoErr    error
}

var (
	_ stow.Item       = (*item)(nil)
	_ stow.ItemRanger = (*item)(nil)
)

func (i *item) ID() string {
	return i.id
}

func (i *item) Name() string {
	return i.id
}

func (i *item) URL() *url.URL {
	url, _ := url.Parse(i.container.blobURL(i.id))
	url.Scheme = "azure"
	return url
}

func (i *item) Size() (int64, error) {
	return i.properties.contentLength, nil
}

func (i *item) Open() (io.ReadCloser, error) {
	res, err := i.client.DownloadStream(context.Background(), i.container.id, i.id, nil)
	if err != nil {
		return nil, err
	}
	return res.Body, nil
}

func (i *item) ETag() (string, error) {
	return i.properties.etag, nil
}

func (i *item) LastMod() (time.Time, error) {
	return i.properties.lastModified, nil
}

func (i *item) Metadata() (map[string]interface{}, error) {
	err := i.ensureInfo()
	if err != nil {
		return nil, errors.Wrap(err, "retrieving metadata")
	}

	return i.metadata, nil
}

func (i *item) ensureInfo() error {
	if i.metadata == nil {
		i.infoOnce.Do(func() {
			res, infoErr := i.container.blobClient(i.id).GetProperties(context.Background(), nil)
			if infoErr != nil {
				i.infoErr = infoErr
				return
			}

			// Azure hands keys back with whatever case the transport gave them,
			// the storage library of old lowercased them and so do we.
			md := make(map[string]string, len(res.Metadata))
			for k, v := range res.Metadata {
				md[strings.ToLower(k)] = str(v)
			}
			mdParsed, infoErr := parseMetadata(md)
			if infoErr != nil {
				i.infoErr = infoErr
				return
			}
			i.metadata = mdParsed
		})
	}

	return i.infoErr
}

func (i *item) getInfo() (stow.Item, error) {
	itemInfo, err := i.container.Item(i.ID())
	if err != nil {
		return nil, err
	}
	return itemInfo, nil
}

// OpenRange opens the item for reading starting at byte start and ending
// at byte end (inclusive).
func (i *item) OpenRange(start, end uint64) (io.ReadCloser, error) {
	res, err := i.client.DownloadStream(context.Background(), i.container.id, i.id, &blob.DownloadStreamOptions{
		Range: blob.HTTPRange{Offset: int64(start), Count: int64(end-start) + 1},
	})
	if err != nil {
		return nil, err
	}
	return res.Body, nil
}
