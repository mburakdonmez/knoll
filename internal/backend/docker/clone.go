package docker

import (
	"context"
	"io"
	"time"

	"github.com/moby/moby/client"

	"github.com/mburakdonmez/knoll/internal/backend"
)

func (b *Backend) Commit(ctx context.Context, containerID, ref string, changes []string, pause bool) (string, error) {
	res, err := b.cli.ContainerCommit(ctx, containerID, client.ContainerCommitOptions{Reference: ref, Changes: changes, NoPause: !pause})
	if err != nil {
		return "", mapErr(err)
	}
	return res.ID, nil
}

func (b *Backend) SaveImage(ctx context.Context, ref string) (io.ReadCloser, error) {
	rc, err := b.cli.ImageSave(ctx, []string{ref})
	if err != nil {
		return nil, mapErr(err)
	}
	return rc, nil
}

func (b *Backend) InspectImage(ctx context.Context, ref string) (backend.Image, error) {
	res, err := b.cli.ImageInspect(ctx, ref)
	if err != nil {
		return backend.Image{}, mapErr(err)
	}
	img := backend.Image{ID: res.ID, Tags: res.RepoTags, Size: res.Size, Arch: normalizeArch(res.Architecture)}
	img.Created, _ = time.Parse(time.RFC3339Nano, res.Created)
	return img, nil
}

func (b *Backend) CopyFrom(ctx context.Context, containerID, path string) (io.ReadCloser, error) {
	res, err := b.cli.CopyFromContainer(ctx, containerID, client.CopyFromContainerOptions{SourcePath: path})
	if err != nil {
		return nil, mapErr(err)
	}
	return res.Content, nil
}

// CopyTo leaves CopyUIDGID off: the daemon then keeps the uid and gid of each tar entry.
func (b *Backend) CopyTo(ctx context.Context, containerID, dir string, tar io.Reader) error {
	_, err := b.cli.CopyToContainer(ctx, containerID, client.CopyToContainerOptions{DestinationPath: dir, Content: tar})
	return mapErr(err)
}
