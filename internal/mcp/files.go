package mcp

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// defaultFilesPath is the folder list_files shows without a path.
const defaultFilesPath = "/home/knoll"

func registerFiles(s *sdk.Server, src ClientSource) {
	readOnly := &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)}

	sdk.AddTool(s, &sdk.Tool{
		Name: "list_files",
		Description: "List a folder of a den (absolute path, default /home/knoll): type, mode, size, modification time and name of each entry, folders first. " +
			"Set hidden to show names that start with a dot, and json for the full entries.",
		Annotations: readOnly,
	}, bindFiles(src, listFiles))

	sdk.AddTool(s, &sdk.Tool{
		Name:        "stat_file",
		Description: "Show one path of a den (absolute path) as JSON: type, size, mode, owner, modification time, and the target of a symbolic link.",
		Annotations: readOnly,
	}, bindFiles(src, statFile))

	sdk.AddTool(s, &sdk.Tool{
		Name:        "make_dir",
		Description: "Make a folder in a den (absolute path), with its missing parent folders. Fails when the path exists.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
	}, bindFiles(src, makeDir))

	sdk.AddTool(s, &sdk.Tool{
		Name: "move_path",
		Description: "Move or rename a file or folder in a den. from and to are absolute paths, and to is the full new path, not the folder to move into. " +
			"Fails when to exists, unless overwrite is true.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false)},
	}, bindFiles(src, movePath))

	sdk.AddTool(s, &sdk.Tool{
		Name:        "delete_path",
		Description: "Delete files and folders in a den (absolute paths). A folder with content needs recursive. This cannot be undone.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
	}, bindFiles(src, deletePath))
}

// bindFiles is bind with a permission hint: a file system permission error is not a team rule.
func bindFiles[In any](src ClientSource, h handler[In]) sdk.ToolHandlerFor[In, any] {
	return func(ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, any, error) {
		t, err := src(ctx)
		if err != nil {
			return nil, nil, err
		}
		ctx, warned := withWarnings(ctx)
		res, out, err := h(ctx, t.Client, in)
		if apiclient.IsPermission(err) {
			err = fmt.Errorf("%w. The den user may not do this: call again with as_root true (needs manage on the den)", err)
		} else {
			err = explain(err)
		}
		res, err = warned(res, err)
		return res, out, err
	}
}

type listFilesInput struct {
	Node   string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den    string `json:"den" jsonschema:"Den id or name."`
	Path   string `json:"path,omitempty" jsonschema:"Absolute path of the folder. Default /home/knoll."`
	Hidden bool   `json:"hidden,omitempty" jsonschema:"Optional: also show names that start with a dot."`
	JSON   bool   `json:"json,omitempty" jsonschema:"Optional: return the full entries as JSON."`
	AsRoot bool   `json:"as_root,omitempty" jsonschema:"Optional: act as root, not as the den user. Use it after a permission denied error. Needs manage on the den."`
}

type pathInput struct {
	Node   string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den    string `json:"den" jsonschema:"Den id or name."`
	Path   string `json:"path" jsonschema:"Absolute path in the den."`
	AsRoot bool   `json:"as_root,omitempty" jsonschema:"Optional: act as root, not as the den user. Use it after a permission denied error. Needs manage on the den."`
}

type movePathInput struct {
	Node      string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den       string `json:"den" jsonschema:"Den id or name."`
	From      string `json:"from" jsonschema:"Absolute path to move."`
	To        string `json:"to" jsonschema:"Absolute new path, including the name."`
	Overwrite bool   `json:"overwrite,omitempty" jsonschema:"Optional: replace an existing to (a folder with all its content)."`
	AsRoot    bool   `json:"as_root,omitempty" jsonschema:"Optional: act as root, not as the den user. Use it after a permission denied error. Needs manage on the den."`
}

type deletePathInput struct {
	Node      string   `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den       string   `json:"den" jsonschema:"Den id or name."`
	Paths     []string `json:"paths" jsonschema:"Absolute paths to delete."`
	Recursive bool     `json:"recursive,omitempty" jsonschema:"Optional: delete folders with their content."`
	AsRoot    bool     `json:"as_root,omitempty" jsonschema:"Optional: act as root, not as the den user. Use it after a permission denied error. Needs manage on the den."`
}

func absolute(paths ...string) error {
	for _, p := range paths {
		if !strings.HasPrefix(p, "/") {
			return fmt.Errorf("path %q is not absolute", p)
		}
	}
	return nil
}

func listFiles(ctx context.Context, c *apiclient.Client, in listFilesInput) (*sdk.CallToolResult, any, error) {
	if in.Path == "" {
		in.Path = defaultFilesPath
	}
	if err := absolute(in.Path); err != nil {
		return nil, nil, err
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	list, err := c.ListFiles(ctx, apiclient.NodeRef(n), b.ID, in.Path, in.Hidden, in.AsRoot)
	if err != nil {
		return nil, nil, err
	}
	if in.JSON {
		res, err := jsonResult(list)
		return res, nil, err
	}
	return textResult(formatFileList(list)), nil, nil
}

// formatFileList is a compact listing: one line per entry with type, mode, size, time and name.
func formatFileList(list *model.FileList) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s: %d entries\n", list.Path, len(list.Entries))
	for _, e := range list.Entries {
		name := e.Name
		switch e.Type {
		case model.FileTypeDir:
			name += "/"
		case model.FileTypeLink:
			name += " -> " + e.LinkTarget
		}
		fmt.Fprintf(&sb, "%s %s %d %s %s\n", e.Type, e.Mode, e.Size, e.MTime.UTC().Format("2006-01-02T15:04:05Z"), name)
	}
	return sb.String()
}

func statFile(ctx context.Context, c *apiclient.Client, in pathInput) (*sdk.CallToolResult, any, error) {
	if err := absolute(in.Path); err != nil {
		return nil, nil, err
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	st, err := c.StatFile(ctx, apiclient.NodeRef(n), b.ID, in.Path, in.AsRoot)
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(st)
	return res, nil, err
}

func makeDir(ctx context.Context, c *apiclient.Client, in pathInput) (*sdk.CallToolResult, any, error) {
	if err := absolute(in.Path); err != nil {
		return nil, nil, err
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	st, err := c.Mkdir(ctx, apiclient.NodeRef(n), b.ID, in.Path, in.AsRoot)
	if err != nil {
		return nil, nil, err
	}
	return textResult(fmt.Sprintf("Made folder %s.", st.Path)), nil, nil
}

func movePath(ctx context.Context, c *apiclient.Client, in movePathInput) (*sdk.CallToolResult, any, error) {
	if err := absolute(in.From, in.To); err != nil {
		return nil, nil, err
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectDestroy)
	if err != nil {
		return nil, nil, err
	}
	st, err := c.MovePath(ctx, apiclient.NodeRef(n), b.ID, model.MoveRequest{From: in.From, To: in.To, Overwrite: in.Overwrite}, in.AsRoot)
	if apiclient.IsExists(err) {
		return nil, nil, fmt.Errorf("%w. Choose another to, or set overwrite true", err)
	}
	if err != nil {
		return nil, nil, err
	}
	return textResult(fmt.Sprintf("Moved %s to %s.", in.From, st.Path)), nil, nil
}

func deletePath(ctx context.Context, c *apiclient.Client, in deletePathInput) (*sdk.CallToolResult, any, error) {
	if len(in.Paths) == 0 {
		return nil, nil, fmt.Errorf("give at least one path")
	}
	if err := absolute(in.Paths...); err != nil {
		return nil, nil, err
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectDestroy)
	if err != nil {
		return nil, nil, err
	}
	err = c.DeletePaths(ctx, apiclient.NodeRef(n), b.ID, model.DeleteRequest{Paths: in.Paths, Recursive: in.Recursive}, in.AsRoot)
	if apiclient.IsNotEmpty(err) {
		return nil, nil, fmt.Errorf("%w. Set recursive true to delete the folder with its content", err)
	}
	if err != nil {
		return nil, nil, err
	}
	return textResult(fmt.Sprintf("Deleted %s.", strings.Join(in.Paths, ", "))), nil, nil
}
