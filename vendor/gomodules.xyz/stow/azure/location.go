package azure

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	azcontainer "github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"

	"gomodules.xyz/stow"
)

type location struct {
	config stow.Config
	client *azblob.Client
}

func (l *location) Close() error {
	return nil // nothing to close
}

func (l *location) CreateContainer(name string) (stow.Container, error) {
	blobAccess := azcontainer.PublicAccessTypeBlob
	_, err := l.client.CreateContainer(context.Background(), name, &azblob.CreateContainerOptions{Access: &blobAccess})
	if err != nil {
		if bloberror.HasCode(err, bloberror.ContainerAlreadyExists) {
			return l.Container(name)
		}
		return nil, err
	}
	container := &container{
		id:     name,
		client: l.client,
	}
	time.Sleep(time.Second * 3)
	return container, nil
}

func (l *location) Containers(prefix, cursor string, count int) ([]stow.Container, string, error) {
	opts := &service.ListContainersOptions{
		MaxResults: maxResults(count),
	}
	if prefix != "" {
		opts.Prefix = to.Ptr(prefix)
	}
	if cursor != stow.CursorStart {
		opts.Marker = to.Ptr(cursor)
	}
	// One page per call, the cursor is the service's NextMarker.
	response, err := l.client.NewListContainersPager(opts).NextPage(context.Background())
	if err != nil {
		return nil, "", err
	}
	containers := make([]stow.Container, len(response.ContainerItems))
	for i, azureContainer := range response.ContainerItems {
		containers[i] = &container{
			id:     str(azureContainer.Name),
			client: l.client,
		}
	}
	return containers, str(response.NextMarker), nil
}

func (l *location) Container(id string) (stow.Container, error) {
	cursor := stow.CursorStart
	for {
		containers, crsr, err := l.Containers(id, cursor, 1)
		if err != nil {
			return nil, stow.ErrNotFound
		}
		for _, i := range containers {
			if i.ID() == id {
				return i, nil
			}
		}

		cursor = crsr
		if cursor == "" {
			break
		}
	}

	return nil, stow.ErrNotFound
}

func (l *location) ItemByURL(url *url.URL) (stow.Item, error) {
	if url.Scheme != "azure" {
		return nil, errors.New("not valid azure URL")
	}
	location := strings.Split(url.Host, ".")[0]
	a, ok := l.config.Config(ConfigAccount)
	if !ok {
		// shouldn't really happen
		return nil, errors.New("missing " + ConfigAccount + " config")
	}
	if a != location {
		return nil, errors.New("wrong azure URL")
	}
	path := strings.TrimLeft(url.Path, "/")
	params := strings.SplitN(path, "/", 2)
	if len(params) != 2 {
		return nil, errors.New("wrong path")
	}
	c, err := l.Container(params[0])
	if err != nil {
		return nil, err
	}
	return c.Item(params[1])
}

func (l *location) RemoveContainer(id string) error {
	_, err := l.client.DeleteContainer(context.Background(), id, nil)
	return err
}
