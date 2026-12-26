package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

type exportInput struct {
	Node string `json:"node,omitempty" jsonschema:"Node ref, id or name of the den. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den  string `json:"den" jsonschema:"Den id or name to export."`
	Path string `json:"path" jsonschema:"Absolute path of the archive file on the machine of this server, for example /home/me/dev.den.tar.zst. ~/ is the home folder. It must not exist."`
	Live bool   `json:"live,omitempty" jsonschema:"Copy a running den without stopping it. Files in /home/knoll can change during the copy. Default false: the den stops for a short time and starts again. A den with delete_on_stop is always copied live."`
}

type importInput struct {
	Node    string `json:"node,omitempty" jsonschema:"Node ref, id or name to create the den on (list_nodes). Needed when more than one node may create dens. Also needed when the only one is not this machine and a relay did not answer, or another node on which you may create dens is offline. Default: the only node that may create dens."`
	Path    string `json:"path" jsonschema:"Absolute path of an archive file of export_den (or knoll den export) on the machine of this server. ~/ is the home folder."`
	Name    string `json:"name,omitempty" jsonschema:"Optional name of the den. Default: the name in the archive, or <name>-copy when a den has it."`
	Runtime string `json:"runtime,omitempty" jsonschema:"Optional runtime: docker or builtin. Default: the default runtime of the node."`
}

// archiveNote says what an archive does not hold.
const archiveNote = "The archive has no secrets, forwards, entrances or routes: attach secrets and create entrances on the new den again when it needs them. Port settings are in it."

func addArchiveTools(s *sdk.Server, src ClientSource) {
	sdk.AddTool(s, &sdk.Tool{
		Name: "export_den",
		Description: "Write a den to an archive file (" + model.DenArchiveExt + ") on the machine of this server: its files inside and outside /home/knoll with owners, modes and links, " +
			"and its settings (kind, resources, display, env, labels, port settings). A running den stops for a short time while Knoll copies it, then starts again; " +
			"live true copies it while it runs. Ask the user before a den that they use stops. " + archiveNote,
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
	}, bind(src, exportDen))
	sdk.AddTool(s, &sdk.Tool{
		Name: "import_den",
		Description: "Make a den from an archive file of export_den on the machine of this server, and start it. Knoll checks the SHA-256 of each part and refuses an unknown format version; " +
			"a refused archive leaves nothing. The isolation is the default of the runtime, or runsc when the archive has runsc: runc never comes from an archive. " + localDenHint + " " + archiveNote,
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
		InputSchema: schema[importInput](func(p map[string]*jsonschema.Schema) {
			p["runtime"].Enum = enum(model.EngineDocker, model.EngineBuiltin)
		}),
	}, bindTarget(src, importDen))
}

// localPath turns ~/ into the home folder and needs an absolute path.
func localPath(p string) (string, error) {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("path %q: give an absolute path", p)
	}
	return filepath.Clean(p), nil
}

func exportDen(ctx context.Context, c *apiclient.Client, in exportInput) (*sdk.CallToolResult, any, error) {
	path, err := localPath(in.Path)
	if err != nil {
		return nil, nil, err
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.CopyEffect(in.Live))
	if err != nil {
		return nil, nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil, nil, fmt.Errorf("%s exists: give another path", path)
	} else if err != nil {
		return nil, nil, err
	}
	written, err := func() (int64, error) {
		rc, _, err := c.ExportDen(ctx, apiclient.NodeRef(n), b.ID, in.Live)
		if err != nil {
			return 0, err
		}
		defer rc.Close()
		return io.Copy(f, rc)
	}()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return nil, nil, fmt.Errorf("export %s: %w", b.Name, err)
	}
	out, err := jsonResult(map[string]any{"den": b.ID, "name": b.Name, "node_ref": apiclient.NodeRef(n), "path": path, "bytes": written})
	if err == nil {
		out.Content = append(out.Content, &sdk.TextContent{Text: "Call import_den with this path to make a den from it. " + archiveNote})
	}
	return out, nil, err
}

func importDen(ctx context.Context, t *apiclient.Target, in importInput) (*sdk.CallToolResult, any, error) {
	c := t.Client
	path, err := localPath(in.Path)
	if err != nil {
		return nil, nil, err
	}
	n, _, err := c.CreateNode(ctx, in.Node)
	if err != nil {
		return nil, nil, fmt.Errorf("%w. Give `node` (a ref from list_nodes)", err)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	b, err := c.ImportDen(ctx, apiclient.NodeRef(n), f, st.Size(), model.ImportDenRequest{Name: in.Name, Engine: in.Runtime})
	if err != nil {
		return nil, nil, err
	}
	out, err := jsonResult(viewOf(b, n))
	if err == nil {
		out.Content = append(out.Content, &sdk.TextContent{Text: archiveNote})
		addLocalNote(ctx, t, out, "import_den", in.Node, n)
	}
	return out, nil, err
}
