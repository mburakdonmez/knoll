// Package mcp serves Knoll to AI agents as a Model Context Protocol server.
// Every tool call goes through an apiclient.Client, so the server works
// against a local hub or a relay.
package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/model"
)

const instructions = `Knoll runs isolated Linux environments called dens on nodes (machines).
A den of kind "desktop" has an XFCE desktop you can see with the screenshot tool and drive with click, type_text, press_keys and the other input tools.
A den of kind "shell" has no display: use exec, read_file and write_file.
Typical flow: list_dens (or create_den), then exec or screenshot, act, screenshot again to check the result.
To record the screen of a desktop den, call start_recording, act, then stop_recording; list_recordings shows the files. A recording has no audio.
A node must be prepared (runtime and den images) before it can create dens: list_nodes shows "ready". If it is not, or create_den says an image is missing, call prepare_node.
Inside a den you are user "knoll" (passwordless sudo), home /home/knoll, Ubuntu 24.04.
A den that needs a password or token gets it from a team secret: list_secrets, then attach_secret_to_den (at the next start) or use_secret_in_den (now, in a running den). The value never reaches you.`

const (
	defaultExecTimeout = 120
	maxExecTimeout     = 3600
	maxOutputBytes     = 64 << 10
	defaultReadMax     = 1 << 20
	maxReadMax         = 8 << 20
	createWaitTimeout  = 15 * time.Minute
	prepareWaitTimeout = 30 * time.Minute
	prepareInterval    = time.Second
	maxWaitSeconds     = 300
)

// ClientSource returns the target a tool call uses. It runs on every call, so
// a server started before `knoll serve` works once the local hub runs.
type ClientSource func(ctx context.Context) (*apiclient.Target, error)

// Static is a ClientSource that always targets c.
func Static(c *apiclient.Client) ClientSource {
	t := apiclient.NewTarget(c)
	return func(context.Context) (*apiclient.Target, error) { return t, nil }
}

// New returns an MCP server whose tools act through the client of src.
func New(src ClientSource) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "knoll", Title: "Knoll", Version: buildinfo.Version}, &sdk.ServerOptions{Instructions: instructions})
	register(s, asAgent(src))
	s.AddReceivingMiddleware(renameOldModes)
	s.AddReceivingMiddleware(withAgent) // outermost: tool calls and hideReveal see the agent
	return s
}

type handler[In any] func(context.Context, *apiclient.Client, In) (*sdk.CallToolResult, any, error)

func bind[In any](src ClientSource, h handler[In]) sdk.ToolHandlerFor[In, any] {
	return bindTarget(src, func(ctx context.Context, t *apiclient.Target, in In) (*sdk.CallToolResult, any, error) {
		return h(ctx, t.Client, in)
	})
}

func bindTarget[In any](src ClientSource, h func(context.Context, *apiclient.Target, In) (*sdk.CallToolResult, any, error)) sdk.ToolHandlerFor[In, any] {
	return func(ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, any, error) {
		t, err := src(ctx)
		if err != nil {
			return nil, nil, err
		}
		ctx, warned := withWarnings(ctx)
		res, out, err := h(ctx, t, in)
		res, err = warned(res, explain(err))
		return res, out, err
	}
}

// withWarnings collects the warnings of the den and node lookups of a tool call. An agent
// does not see stderr, so warned adds them to the result or to the error.
func withWarnings(ctx context.Context) (_ context.Context, warned func(*sdk.CallToolResult, error) (*sdk.CallToolResult, error)) {
	var msgs []string
	ctx = apiclient.WithWarnings(ctx, func(msg string) { msgs = append(msgs, msg) })
	return ctx, func(res *sdk.CallToolResult, err error) (*sdk.CallToolResult, error) {
		if len(msgs) == 0 {
			return res, err
		}
		text := strings.Join(msgs, "\n")
		if err != nil {
			return res, fmt.Errorf("%w. %s", err, text)
		}
		if res != nil {
			res.Content = append(res.Content, &sdk.TextContent{Text: text})
		}
		return res, nil
	}
}

// explain adds the next step to API errors an agent cannot fix by retrying.
func explain(err error) error {
	switch {
	case err == nil:
		return nil
	case apiclient.IsUnavailable(err) && strings.Contains(strings.ToLower(err.Error()), "runtime"):
		return fmt.Errorf("%w. Call list_runtimes to see the state of the runtimes, then prepare_node to set one up", err)
	case apiclient.IsForbidden(err):
		return fmt.Errorf("%w. Your role or the team's permission rules do not allow this: ask a manager of the team for access, or use another den", err)
	case apiclient.IsQuotaExceeded(err):
		return fmt.Errorf("%w. The team reached a limit of its plan: remove dens you do not need, or ask the team owner to add seats", err)
	case apiclient.IsUnauthorized(err):
		return fmt.Errorf("%w. The session is not valid: ask the user to sign in again with `knoll login`", err)
	}
	return err
}

// schema infers the input schema of T and lets mod add enums and bounds.
func schema[T any](mod func(props map[string]*jsonschema.Schema)) *jsonschema.Schema {
	s, err := jsonschema.For[T](nil)
	if err != nil {
		panic(fmt.Sprintf("schema for %T: %v", *new(T), err))
	}
	if mod != nil {
		mod(s.Properties)
	}
	return s
}

func enum(values ...string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

func textResult(text string) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}
}

func jsonResult(v any) (*sdk.CallToolResult, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode result: %w", err)
	}
	return textResult(string(b)), nil
}

func coordinates(props map[string]*jsonschema.Schema, names ...string) {
	for _, n := range names {
		props[n].Minimum = new(0.0)
	}
}

func buttonEnum(props map[string]*jsonschema.Schema) {
	props["button"].Enum = enum("left", "right", "middle")
}

func register(s *sdk.Server, src ClientSource) {
	readOnly := &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)}
	acts := &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)}

	sdk.AddTool(s, &sdk.Tool{
		Name: "list_teams",
		Description: "List the teams you can use, with the profile and relay they come from, your role and the usage. " +
			"Teams on a relay with plans also show the plan limits. " +
			"Nodes and dens belong to a team. list_nodes shows the team of each node.",
		Annotations: readOnly,
	}, bindTarget(src, listTeams))

	sdk.AddTool(s, &sdk.Tool{
		Name: "list_nodes",
		Description: "List the nodes (machines) that can run dens, with their ref, id, name, team, tags, online state, den counts, " +
			"whether the node is ready (its default runtime and den images are set up), the default runtime, every runtime (id, ready, default) and the image status. " +
			"Use the node ref (or a unique id or name) as the optional `node` argument of the other tools. Call prepare_node for a node that is not ready.",
		Annotations: readOnly,
	}, bind(src, listNodes))

	sdk.AddTool(s, &sdk.Tool{
		Name: "list_dens",
		Description: "List dens of every node (local and every team) with their id, name, node ref and name, team, kind (desktop or shell), state and display size. " +
			"Nodes that did not answer are in `errors`. With `node`, lists one node.",
		Annotations: readOnly,
	}, bind(src, listDens))

	sdk.AddTool(s, &sdk.Tool{
		Name: "list_runtimes",
		Description: "List the runtimes of nodes: where dens run (\"docker\": an existing Docker engine, \"builtin\": the gVisor runtime Knoll installs). " +
			"A node can run both. Shows which one is the default, its status and, when it is not ready, why and how to fix it. " +
			"Call prepare_node to set one up. Without `node`, lists every online node.",
		Annotations: readOnly,
	}, bind(src, listRuntimes))

	sdk.AddTool(s, &sdk.Tool{
		Name: "prepare_node",
		Description: "Prepare a node so it can create dens: queue the jobs that install and start a runtime when needed and download (or build) the den images. " +
			"The jobs can take several minutes and download up to a few GB. Without `runtime` it prepares the default runtime; a runtime you name becomes the default only " +
			"when the node has none. Without `source` the node's image_source setting applies (release by default). By default it waits until the jobs end and returns them " +
			"(each with state done, failed or canceled). When release images are not available the error says why: ask the user, then call again with source \"build\". " +
			"Calling it while its jobs run returns those jobs.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(true)},
		InputSchema: schema[prepareInput](func(p map[string]*jsonschema.Schema) {
			p["runtime"].Enum = enum(model.EngineDocker, model.EngineBuiltin)
			p["source"].Enum = enum(model.ImageSourceRelease, model.ImageSourceBuild)
			p["images"].Items.Enum = enum(string(model.KindDesktop), string(model.KindShell))
		}),
	}, bind(src, prepareNode))

	sdk.AddTool(s, &sdk.Tool{
		Name: "list_jobs",
		Description: "List the jobs of nodes: the long tasks that set up runtimes and get den images (download, load, build). " +
			"Each job has an id, a title, a state (queued, running, done, failed, canceled), the progress while it runs and the error when it failed. " +
			"Without `node`, lists every online node.",
		Annotations: readOnly,
	}, bind(src, listJobs))

	sdk.AddTool(s, &sdk.Tool{
		Name:        "cancel_job",
		Description: "Cancel a queued or running job of a node. Nothing the job made stays, and jobs that wait for it are canceled too. Returns the job.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false)},
	}, bind(src, cancelJob))

	sdk.AddTool(s, &sdk.Tool{
		Name: "create_den",
		Description: "Create a new den and, by default, wait until it is running. " +
			"kind \"desktop\" gives a graphical XFCE desktop for screenshot and input tools; kind \"shell\" gives a command line only. Returns the den, including its id and name. " +
			"Give `node` (a ref from list_nodes) when more than one node may create dens. Also give it when the den would not be on this machine and a relay did not answer, or another node on which you may create dens is offline. " + localDenHint + " " +
			"With delete_on_stop the den exists only while it runs: any stop deletes it with its files. " +
			"When the image of the kind is not ready on the runtime, it fails without creating anything and names both options: download (source release) or build on the node (source build) with prepare_node.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
		InputSchema: schema[createInput](func(p map[string]*jsonschema.Schema) {
			p["kind"].Enum = enum(string(model.KindDesktop), string(model.KindShell))
			p["runtime"].Enum = enum(model.EngineDocker, model.EngineBuiltin)
			p["isolation"].Enum = enum(model.RuntimeAuto, model.RuntimeRunc, model.RuntimeRunsc)
			p["cpus"].Minimum = new(0.0)
			p["memory_mb"].Minimum = new(0.0)
			p["display_width"].Minimum = new(0.0)
			p["display_height"].Minimum = new(0.0)
		}),
	}, bindTarget(src, createDen))

	sdk.AddTool(s, &sdk.Tool{
		Name: "clone_den",
		Description: "Copy a den to a new den, with its files inside and outside /home/knoll, on the same node, another runtime or another node of the team (to_node). " +
			"A running den stops for a short time while Knoll copies it, then starts again; live true copies it while it runs. A den with delete_on_stop is always copied while it runs: a stop would delete it. " +
			"The source is not changed otherwise. The clone gets the port settings and tags, but no forwards, entrances, routes or secrets, and delete_on_stop only when you set it. " +
			"By default it waits until the clone runs and returns it. " +
			"When something blocks the clone, it fails without changing anything and names the call that fixes it (for example prepare_node).",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
		InputSchema: schema[cloneInput](func(p map[string]*jsonschema.Schema) {
			p["runtime"].Enum = enum(model.EngineDocker, model.EngineBuiltin)
			p["isolation"].Enum = enum(model.RuntimeAuto, model.RuntimeRunc, model.RuntimeRunsc)
			p["root_fs"].Enum = enum(model.RootFSKeep, model.RootFSDrop)
		}),
	}, bindTarget(src, cloneDen))
	addArchiveTools(s, src)

	sdk.AddTool(s, &sdk.Tool{
		Name: "delete_den",
		Description: "Delete a den and everything in it. This cannot be undone. " +
			"It refuses a den with engine_other true (its container is in another engine than the one in use) and deletes nothing. " +
			"With forget true, it removes only such a den from Knoll and deletes no files: use it only when the user says that the engine of the den was reset or removed. " +
			"Secret values stay in the den. If its engine is used again, the den comes back as a den of this computer only, not in the team.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
	}, bind(src, deleteDen))

	sdk.AddTool(s, &sdk.Tool{
		Name: "start_den",
		Description: "Start a stopped den. Files in the den are kept across stop and start. " +
			"A den in the state error can still run: then this waits again until it is ready, and restart_den stops it first. " +
			"Do not use it for a den with delete_on_stop in the state error: a node with Knoll 0.3.1 or older deletes that den.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}, bind(src, startDen))

	sdk.AddTool(s, &sdk.Tool{
		Name: "stop_den",
		Description: "Stop a running den. Running programs end; files are kept. It also ends a start_den or restart_den of the den that runs. " +
			"A den with delete_on_stop (see list_dens) is deleted with its files: the result has deleted true. Use restart_den to keep it.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
	}, bind(src, stopDen))

	sdk.AddTool(s, &sdk.Tool{
		Name: "restart_den",
		Description: "Stop a den and start it again, as one action, also in the state error: running programs end, files are kept. " +
			"A den with delete_on_stop stays, but it is deleted with its files if it does not start again.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false)},
	}, bind(src, restartDen))

	sdk.AddTool(s, &sdk.Tool{
		Name: "set_delete_on_stop",
		Description: "Turn delete when stopped of a den on or off. On: the den is deleted with its files when it stops; it must run. " +
			"Off: the den stays when it stops; this also works in the state error and while the den starts or restarts, but a node with Knoll 0.3.2 or older needs a running den. Needs manage on the den, and also delete to turn it on. Returns the den.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
	}, bind(src, setDeleteOnStop))

	sdk.AddTool(s, &sdk.Tool{
		Name: "exec",
		Description: "Run a command in a den and wait for it to finish. Give exactly one of `command` (program and arguments, no shell) or `script` (run with /bin/bash -lc, so pipes, redirects and && work). " +
			"Runs as user knoll in /home/knoll unless `user` or `workdir` is set. Returns the exit code, stdout and stderr. A non-zero exit code is reported in the result, not as a tool error. " +
			"Do not start programs that never exit (servers, GUI apps) without backgrounding them, for example `nohup firefox >/dev/null 2>&1 &`.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(true)},
		InputSchema: schema[execInput](func(p map[string]*jsonschema.Schema) {
			p["timeout_sec"].Minimum = new(1.0)
			p["timeout_sec"].Maximum = new(float64(maxExecTimeout))
		}),
	}, bind(src, exec))

	sdk.AddTool(s, &sdk.Tool{
		Name: "read_file",
		Description: "Read a file from a den by absolute path. Text files are returned as text, PNG/JPEG/GIF/WebP images as image content, other binary files as base64. " +
			"Fails when the file is larger than max_bytes (default 1 MiB).",
		Annotations: readOnly,
		InputSchema: schema[readFileInput](func(p map[string]*jsonschema.Schema) {
			p["max_bytes"].Minimum = new(1.0)
			p["max_bytes"].Maximum = new(float64(maxReadMax))
		}),
	}, bindFiles(src, readFile))

	sdk.AddTool(s, &sdk.Tool{
		Name:        "write_file",
		Description: "Write a file in a den by absolute path. Replaces the file when it exists and creates missing parent directories. Set `base64` to true to write binary content given as base64.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
	}, bindFiles(src, writeFile))

	sdk.AddTool(s, &sdk.Tool{
		Name: "screenshot",
		Description: "Take a PNG screenshot of the desktop of a desktop den. Returns the image and its size in pixels. " +
			"Coordinates for click, double_click, move_mouse, drag and scroll are pixels in this image, with (0,0) at the top-left corner. Take a new screenshot after acting to check the result. " +
			"Set save_on_node_dir to also save the PNG on the node host; the result names the file.",
		Annotations: acts,
	}, bind(src, screenshot))

	sdk.AddTool(s, &sdk.Tool{
		Name: "click",
		Description: "Move the mouse to (x, y) in screenshot pixels and click once. Default button is left. " +
			"`motion` sets how the pointer moves there first: instant (default) for speed; human for sites that watch the pointer. " +
			"The click is always exactly on (x, y).",
		Annotations: acts,
		InputSchema: schema[clickInput](func(p map[string]*jsonschema.Schema) {
			coordinates(p, "x", "y")
			buttonEnum(p)
			motionSchema(p)
		}),
	}, bind(src, click))

	sdk.AddTool(s, &sdk.Tool{
		Name: "double_click",
		Description: "Move the mouse to (x, y) in screenshot pixels and double-click with the left button, for example to open a desktop icon or select a word. " +
			"`motion` sets how the pointer moves there first: instant (default) for speed; human for sites that watch the pointer.",
		Annotations: acts,
		InputSchema: schema[pointInput](func(p map[string]*jsonschema.Schema) {
			coordinates(p, "x", "y")
			motionSchema(p)
		}),
	}, bind(src, doubleClick))

	sdk.AddTool(s, &sdk.Tool{
		Name: "move_mouse",
		Description: "Move the mouse to (x, y) in screenshot pixels without clicking, for example to show a tooltip or open a hover menu. " +
			"`motion` sets the path and the time: instant (default) for speed; linear or linear-ease for a steady move; " +
			"human for sites that watch the pointer. The call returns when the pointer is on (x, y).",
		Annotations: acts,
		InputSchema: schema[pointInput](func(p map[string]*jsonschema.Schema) {
			coordinates(p, "x", "y")
			motionSchema(p)
		}),
	}, bind(src, moveMouse))

	sdk.AddTool(s, &sdk.Tool{
		Name: "drag",
		Description: "Press a mouse button at (from_x, from_y), move to (to_x, to_y) and release, all in screenshot pixels. Use it to move windows, select text or drag files. " +
			"`motion` sets how the pointer moves to the start and then drags: instant (default) for speed; human for sites that watch the pointer.",
		Annotations: acts,
		InputSchema: schema[dragInput](func(p map[string]*jsonschema.Schema) {
			coordinates(p, "from_x", "from_y", "to_x", "to_y")
			buttonEnum(p)
			motionSchema(p)
		}),
	}, bind(src, drag))

	sdk.AddTool(s, &sdk.Tool{
		Name: "type_text",
		Description: "Type text with the keyboard into the focused window, as if typed by a person. Click the target field first. Use press_keys for Enter, Tab and shortcuts. " +
			"`typing` sets the wait between keys: immediate (default) for terminals, editors and long text; fixed for apps that drop fast keys; " +
			"human for sites that watch the typing rhythm. The call returns when the typing ends. The estimated time may be at most 5 minutes; the call can take longer. For a long text, use immediate or split the text. " +
			"Characters outside ASCII need python3 in the den. With more than 10 different ones in a text, an app that is busy for more than about 0.25 s can get a wrong character without an error: then the clipboard is safer.",
		Annotations: acts,
		InputSchema: schema[typeInput](func(p map[string]*jsonschema.Schema) { typingSchema(p, true) }),
	}, bind(src, typeText))

	sdk.AddTool(s, &sdk.Tool{
		Name: "press_keys",
		Description: "Press a key or a key combination in the focused window. Use xdotool key names joined with \"+\": " +
			"\"Return\", \"Tab\", \"Escape\", \"Delete\", \"Up\", \"Down\", \"Left\", \"Right\", \"Home\", \"End\", \"Page_Up\", \"F5\", \"ctrl+c\", \"ctrl+shift+t\", \"alt+F4\", \"super\". " +
			"To press several in a row, put them in one string with a blank between them, for example \"ctrl+a Delete\". " +
			"`typing` (fixed or human) sets the wait between the keys of such a sequence.",
		Annotations: acts,
		InputSchema: schema[keysInput](func(p map[string]*jsonschema.Schema) { typingSchema(p, false) }),
	}, bind(src, pressKeys))

	sdk.AddTool(s, &sdk.Tool{
		Name:        "scroll",
		Description: "Move the mouse to (x, y) in screenshot pixels and turn the mouse wheel. `amount` is the number of wheel clicks (default 3); one click scrolls a few lines.",
		Annotations: acts,
		InputSchema: schema[scrollInput](func(p map[string]*jsonschema.Schema) {
			coordinates(p, "x", "y")
			p["direction"].Enum = enum("up", "down", "left", "right")
			p["amount"].Minimum = new(1.0)
			p["amount"].Maximum = new(50.0)
		}),
	}, bind(src, scroll))

	sdk.AddTool(s, &sdk.Tool{
		Name:        "wait",
		Description: fmt.Sprintf("Wait a number of seconds (at most %d), for example for a page or program to load before the next screenshot.", maxWaitSeconds),
		Annotations: readOnly,
		InputSchema: schema[waitInput](func(p map[string]*jsonschema.Schema) {
			p["seconds"].Minimum = new(0.0)
			p["seconds"].Maximum = new(float64(maxWaitSeconds))
		}),
	}, wait)
	registerFiles(s, src)
	registerPorts(s, src)
	registerRecording(s, src)
	registerSecrets(s, src)
	registerUsage(s, src)
	registerActivity(s, src)
	registerAdmin(s, src)
	registerUpgrade(s, src)
}

type emptyInput struct{}

type nodeInput struct {
	Node string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional."`
}

type denInput struct {
	Node string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den  string `json:"den" jsonschema:"Den id or name."`
}

type deleteInput struct {
	Node   string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den    string `json:"den" jsonschema:"Den id or name."`
	Forget bool   `json:"forget,omitempty" jsonschema:"Remove a den whose engine is gone from Knoll only. Its files are not deleted. Refused for a den that Knoll can delete."`
}

type screenshotInput struct {
	Node          string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den           string `json:"den" jsonschema:"Den id or name."`
	SaveOnNodeDir string `json:"save_on_node_dir,omitempty" jsonschema:"Optional folder on the node host, inside the node's record folders. When set, the PNG is also saved there."`
}

type createInput struct {
	Node          string  `json:"node,omitempty" jsonschema:"Node ref, id or name to create the den on (list_nodes). Needed when more than one node may create dens. Also needed when the only one is not this machine and a relay did not answer, or another node on which you may create dens is offline. Default: the only node that may create dens."`
	Kind          string  `json:"kind" jsonschema:"desktop (graphical XFCE desktop) or shell (command line only)."`
	Name          string  `json:"name,omitempty" jsonschema:"Optional name, lowercase letters, digits and dashes, at most 40 characters, unique on the node. Generated when empty."`
	Runtime       string  `json:"runtime,omitempty" jsonschema:"Optional runtime to run on: docker or builtin. Default: the default runtime of the node."`
	Isolation     string  `json:"isolation,omitempty" jsonschema:"Optional OCI runtime: auto (default), runsc (gVisor, stronger isolation) or runc."`
	Image         string  `json:"image,omitempty" jsonschema:"Optional container image instead of the Knoll image of this kind."`
	CPUs          float64 `json:"cpus,omitempty" jsonschema:"Optional CPU limit, for example 2. 0 takes the kind default: desktop 2, shell 1, at most the node CPUs."`
	MemoryMB      int     `json:"memory_mb,omitempty" jsonschema:"Optional memory limit in MiB, for example 4096. 0 takes the kind default: desktop 4096, shell 2048, at most the node memory."`
	DisplayWidth  int     `json:"display_width,omitempty" jsonschema:"Optional desktop width in pixels (desktop only, default 1280)."`
	DisplayHeight int     `json:"display_height,omitempty" jsonschema:"Optional desktop height in pixels (desktop only, default 800)."`
	Wait          *bool   `json:"wait,omitempty" jsonschema:"Wait until the den is running (default true)."`
	DeleteOnStop  bool    `json:"delete_on_stop,omitempty" jsonschema:"Delete the den when it stops: stop_den, the end of its main process, a stop by the runtime, a failed creation or a restart_den that does not start it again. Else restart_den keeps it. Optional: false. Good for a one-off task."`
}

// deleteOnStopInput is the input of set_delete_on_stop.
type deleteOnStopInput struct {
	Node         string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den          string `json:"den" jsonschema:"Den id or name."`
	DeleteOnStop bool   `json:"delete_on_stop" jsonschema:"true: delete the den when it stops (it must run). false: keep it when it stops, also a den in the state error."`
}

type prepareInput struct {
	Node    string   `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: defaults to the local node, or the only node."`
	Runtime string   `json:"runtime,omitempty" jsonschema:"Optional runtime to set up: docker or builtin. Default: the default runtime of the node."`
	Images  []string `json:"images,omitempty" jsonschema:"Den images to get: desktop, shell. Default both."`
	Source  string   `json:"source,omitempty" jsonschema:"Optional image source: release (download the signed images) or build (build them on the node, slower). Default: the image_source setting of the node."`
	Wait    *bool    `json:"wait,omitempty" jsonschema:"Wait until the jobs end (default true)."`
}

type jobInput struct {
	Node string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: defaults to the local node, or the only node."`
	Job  string `json:"job" jsonschema:"Job id, from list_jobs or prepare_node."`
}

type execInput struct {
	Node       string            `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den        string            `json:"den" jsonschema:"Den id or name."`
	Command    []string          `json:"command,omitempty" jsonschema:"Program and arguments, run without a shell, for example [\"ls\", \"-la\", \"/tmp\"]. Give this or script."`
	Script     string            `json:"script,omitempty" jsonschema:"Shell script run with /bin/bash -lc. Give this or command."`
	Stdin      string            `json:"stdin,omitempty" jsonschema:"Optional text sent to the standard input."`
	Workdir    string            `json:"workdir,omitempty" jsonschema:"Optional working directory (absolute path)."`
	User       string            `json:"user,omitempty" jsonschema:"Optional user to run as, for example root. Default knoll."`
	Env        map[string]string `json:"env,omitempty" jsonschema:"Optional extra environment variables."`
	TimeoutSec int               `json:"timeout_sec,omitempty" jsonschema:"Optional timeout in seconds (default 120). The command is killed when it runs longer."`
}

type readFileInput struct {
	Node     string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den      string `json:"den" jsonschema:"Den id or name."`
	Path     string `json:"path" jsonschema:"Absolute path of the file in the den."`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"Optional size limit in bytes (default 1048576)."`
	AsRoot   bool   `json:"as_root,omitempty" jsonschema:"Optional: act as root, not as the den user. Use it after a permission denied error. Needs manage on the den."`
}

type writeFileInput struct {
	Node    string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den     string `json:"den" jsonschema:"Den id or name."`
	Path    string `json:"path" jsonschema:"Absolute path of the file in the den."`
	Content string `json:"content" jsonschema:"File content: text, or base64 when base64 is true."`
	Base64  bool   `json:"base64,omitempty" jsonschema:"Content is base64-encoded binary data."`
	AsRoot  bool   `json:"as_root,omitempty" jsonschema:"Optional: act as root, not as the den user. Use it after a permission denied error. Needs manage on the den."`
}

type pointInput struct {
	Node   string               `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den    string               `json:"den" jsonschema:"Den id or name."`
	X      int                  `json:"x" jsonschema:"Horizontal position in screenshot pixels from the left edge."`
	Y      int                  `json:"y" jsonschema:"Vertical position in screenshot pixels from the top edge."`
	Motion *model.MotionOptions `json:"motion,omitempty" jsonschema:"Optional: how the pointer moves from where it is to the target. Default: instant."`
}

type clickInput struct {
	Node   string               `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den    string               `json:"den" jsonschema:"Den id or name."`
	X      int                  `json:"x" jsonschema:"Horizontal position in screenshot pixels from the left edge."`
	Y      int                  `json:"y" jsonschema:"Vertical position in screenshot pixels from the top edge."`
	Button string               `json:"button,omitempty" jsonschema:"Mouse button: left (default), right or middle."`
	Motion *model.MotionOptions `json:"motion,omitempty" jsonschema:"Optional: how the pointer moves from where it is to the target before the click. Default: instant."`
}

type dragInput struct {
	Node   string               `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den    string               `json:"den" jsonschema:"Den id or name."`
	FromX  int                  `json:"from_x" jsonschema:"Start position, screenshot pixels from the left edge."`
	FromY  int                  `json:"from_y" jsonschema:"Start position, screenshot pixels from the top edge."`
	ToX    int                  `json:"to_x" jsonschema:"End position, screenshot pixels from the left edge."`
	ToY    int                  `json:"to_y" jsonschema:"End position, screenshot pixels from the top edge."`
	Button string               `json:"button,omitempty" jsonschema:"Mouse button: left (default), right or middle."`
	Motion *model.MotionOptions `json:"motion,omitempty" jsonschema:"Optional: how the pointer moves to the start and then to the end. Default: instant."`
}

type typeInput struct {
	Node   string               `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den    string               `json:"den" jsonschema:"Den id or name."`
	Text   string               `json:"text" jsonschema:"Text to type. Use press_keys for Enter."`
	Typing *model.TypingOptions `json:"typing,omitempty" jsonschema:"Optional: the wait between keys. Default: immediate."`
}

type keysInput struct {
	Node   string               `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den    string               `json:"den" jsonschema:"Den id or name."`
	Keys   string               `json:"keys" jsonschema:"xdotool key names joined with +, for example Return or ctrl+l. Put a blank between several presses."`
	Typing *model.TypingOptions `json:"typing,omitempty" jsonschema:"Optional: the wait between the keys of a sequence. Default: immediate."`
}

type scrollInput struct {
	Node      string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den       string `json:"den" jsonschema:"Den id or name."`
	X         int    `json:"x" jsonschema:"Horizontal position in screenshot pixels of the area to scroll."`
	Y         int    `json:"y" jsonschema:"Vertical position in screenshot pixels of the area to scroll."`
	Direction string `json:"direction" jsonschema:"up, down, left or right."`
	Amount    int    `json:"amount,omitempty" jsonschema:"Number of wheel clicks (default 3)."`
}

type waitInput struct {
	Seconds float64 `json:"seconds" jsonschema:"Seconds to wait, fractions allowed."`
}

// denView is what tools show of a den: no VNC password.
type denView struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	NodeID    string          `json:"node_id"`
	NodeRef   string          `json:"node_ref"`
	NodeName  string          `json:"node_name,omitempty"`
	Team      string          `json:"team,omitempty"`
	Tags      []string        `json:"tags,omitempty"`
	CreatedBy string          `json:"created_by,omitempty"`
	Allowed   []string        `json:"allowed,omitempty"`
	Kind      model.DenKind   `json:"kind"`
	State     model.DenState  `json:"state"`
	Error     string          `json:"error,omitempty"`
	Runtime   string          `json:"runtime"`
	Isolation string          `json:"isolation"`
	Image     string          `json:"image"`
	Display   *model.Display  `json:"display,omitempty"`
	Resources model.Resources `json:"resources"`
	CreatedAt time.Time       `json:"created_at"`
	// DeleteOnStop: the den is deleted when it stops. Deleted: a stop deleted it.
	DeleteOnStop bool `json:"delete_on_stop,omitempty"`
	Deleted      bool `json:"deleted,omitempty"`
}

func viewOf(b *model.Den, n *model.NodeSummary) denView {
	v := denView{
		ID: b.ID, Name: b.Name, NodeID: n.ID, NodeRef: apiclient.NodeRef(n), NodeName: n.Name, Team: n.TeamName, Tags: b.Tags, Allowed: b.Allowed,
		Kind: b.Kind, State: b.State, Error: b.Error, Runtime: b.Engine, Isolation: b.Isolation, Image: b.Image, Display: b.Display, Resources: b.Resources, CreatedAt: b.CreatedAt,
		DeleteOnStop: b.DeleteOnStop, Deleted: b.Deleted,
	}
	if b.CreatedBy != nil {
		v.CreatedBy = b.CreatedBy.Email
	}
	return v
}

// teamsResult is what list_teams returns.
type teamsResult struct {
	Teams  []teamView `json:"teams"`
	Errors string     `json:"errors,omitempty"`
}

// teamView is what list_teams shows of a team. Plan is nil when the relay has plans off.
type teamView struct {
	apiclient.ProfileTeam
	Plan *model.TeamPlan `json:"plan,omitempty"`
}

func listTeams(ctx context.Context, t *apiclient.Target, _ emptyInput) (*sdk.CallToolResult, any, error) {
	teams, err := t.AllTeams(ctx)
	if len(teams) == 0 && err != nil {
		return nil, nil, err
	}
	out := teamsResult{Teams: make([]teamView, 0, len(teams))}
	for _, tm := range teams {
		v := teamView{ProfileTeam: tm}
		if tm.Plan.On() {
			v.Plan = &tm.Plan
		}
		out.Teams = append(out.Teams, v)
	}
	if err != nil {
		out.Errors = err.Error()
	}
	res, err := jsonResult(out)
	return res, nil, err
}

// nodeView is what list_nodes shows of a node.
type nodeView struct {
	ID             string            `json:"id"`
	Ref            string            `json:"ref"`
	Name           string            `json:"name"`
	Team           string            `json:"team,omitempty"`
	Tags           []string          `json:"tags,omitempty"`
	Allowed        []string          `json:"allowed,omitempty"`
	OS             string            `json:"os"`
	Arch           string            `json:"arch"`
	Online         bool              `json:"online"`
	Local          bool              `json:"local"`
	Dens           model.DenCounts   `json:"dens"`
	Ready          bool              `json:"ready"`
	DefaultRuntime string            `json:"default_runtime"`
	Runtimes       []runtimeView     `json:"runtimes"`
	Images         []model.NodeImage `json:"images"` // of the default runtime
}

type runtimeView struct {
	ID         string          `json:"id"`
	Ready      bool            `json:"ready"`
	Default    bool            `json:"default"`
	Kinds      []model.DenKind `json:"kinds,omitempty"`
	Isolations []string        `json:"isolations,omitempty"`
	Hints      []string        `json:"hints,omitempty"`
}

func nodeViewOf(n *model.NodeSummary) nodeView {
	v := nodeView{
		ID: n.ID, Ref: apiclient.NodeRef(n), Name: n.Name, Team: n.TeamName, Tags: n.Tags, Allowed: n.Allowed, OS: n.OS, Arch: n.Arch,
		Online: n.Online, Local: n.Local, Dens: n.Dens, Ready: n.Ready, DefaultRuntime: n.DefaultEngine,
		Runtimes: []runtimeView{}, Images: n.Images,
	}
	if v.Images == nil {
		v.Images = []model.NodeImage{}
	}
	for _, e := range n.Engines {
		v.Runtimes = append(v.Runtimes, runtimeView{ID: e.ID, Ready: e.Ready, Default: e.Default, Kinds: e.Kinds, Isolations: e.Isolations, Hints: e.Hints})
	}
	return v
}

func listNodes(ctx context.Context, c *apiclient.Client, _ emptyInput) (*sdk.CallToolResult, any, error) {
	nodes, err := c.Nodes(ctx)
	if err != nil {
		return nil, nil, err
	}
	out := make([]nodeView, len(nodes))
	for i := range nodes {
		out[i] = nodeViewOf(&nodes[i])
	}
	res, err := jsonResult(out)
	return res, nil, err
}

// targetNodes is the node named by ref, or every online node when ref is empty.
func targetNodes(ctx context.Context, c *apiclient.Client, ref string) ([]model.NodeSummary, error) {
	if ref != "" {
		n, err := c.ResolveNode(ctx, ref, apiclient.EffectOther)
		if err != nil {
			return nil, err
		}
		return []model.NodeSummary{*n}, nil
	}
	nodes, err := c.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	var out []model.NodeSummary
	for _, n := range nodes {
		if n.Online || n.Local {
			out = append(out, n)
		}
	}
	return out, nil
}

// perNode calls f for each target node. With an explicit node an error fails
// the call; otherwise failures are collected so the other nodes still show.
func perNode(ctx context.Context, c *apiclient.Client, ref string, f func(model.NodeSummary) error) ([]string, error) {
	targets, err := targetNodes(ctx, c, ref)
	if err != nil {
		return nil, err
	}
	var failed []string
	for _, n := range targets {
		if err := f(n); err != nil {
			if ref != "" {
				return nil, err
			}
			failed = append(failed, fmt.Sprintf("node %s: %v", n.Name, err))
		}
	}
	return failed, nil
}

func listResult(v any, failed []string) (*sdk.CallToolResult, any, error) {
	res, err := jsonResult(v)
	if err != nil {
		return nil, nil, err
	}
	if len(failed) > 0 {
		res.Content = append(res.Content, &sdk.TextContent{Text: "Some nodes could not be listed: " + strings.Join(failed, "; ")})
	}
	return res, nil, nil
}

// densResult is what list_dens returns.
type densResult struct {
	Dens   []denView            `json:"dens"`
	Errors []model.DenListError `json:"errors,omitempty"`
}

func listDens(ctx context.Context, c *apiclient.Client, in nodeInput) (*sdk.CallToolResult, any, error) {
	ref := ""
	if in.Node != "" {
		n, err := c.ResolveNode(ctx, in.Node, apiclient.EffectOther)
		if err != nil {
			return nil, nil, err
		}
		ref = apiclient.NodeRef(n)
	}
	list, err := c.AllDens(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	out := densResult{Dens: make([]denView, len(list.Dens)), Errors: list.Errors}
	for i, e := range list.Dens {
		n := apiclient.EntryNode(e)
		out.Dens[i] = viewOf(&e.Den, &n)
	}
	res, err := jsonResult(out)
	return res, nil, err
}

type nodeRuntimes struct {
	NodeID   string         `json:"node_id"`
	NodeRef  string         `json:"node_ref"`
	NodeName string         `json:"node_name"`
	Runtimes []model.Engine `json:"runtimes"`
}

func listRuntimes(ctx context.Context, c *apiclient.Client, in nodeInput) (*sdk.CallToolResult, any, error) {
	out := []nodeRuntimes{}
	failed, err := perNode(ctx, c, in.Node, func(n model.NodeSummary) error {
		engines, err := c.ListEngines(ctx, apiclient.NodeRef(&n))
		if err != nil {
			return err
		}
		if engines == nil {
			engines = []model.Engine{}
		}
		out = append(out, nodeRuntimes{NodeID: n.ID, NodeRef: apiclient.NodeRef(&n), NodeName: n.Name, Runtimes: engines})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return listResult(out, failed)
}

func createDen(ctx context.Context, t *apiclient.Target, in createInput) (*sdk.CallToolResult, any, error) {
	c := t.Client
	n, _, err := c.CreateNode(ctx, in.Node)
	if err != nil {
		return nil, nil, fmt.Errorf("%w. Give `node` (a ref from list_nodes)", err)
	}
	req := model.CreateDenRequest{
		Name:      in.Name,
		Kind:      model.DenKind(in.Kind),
		Engine:    in.Runtime,
		Isolation: in.Isolation,
		Image:     in.Image,
		Resources: model.Resources{CPUs: in.CPUs, MemoryMB: in.MemoryMB},

		DeleteOnStop: in.DeleteOnStop,
	}
	if in.DisplayWidth > 0 || in.DisplayHeight > 0 {
		if in.DisplayWidth <= 0 || in.DisplayHeight <= 0 {
			return nil, nil, errors.New("give both display_width and display_height")
		}
		req.Display = &model.Display{Width: in.DisplayWidth, Height: in.DisplayHeight}
	}
	b, err := c.CreateDen(ctx, apiclient.NodeRef(n), req)
	if kind, engine, ok := apiclient.IsImageMissing(err); ok {
		return nil, nil, imageMissingError(err, n, kind, engine)
	}
	if err != nil {
		return nil, nil, err
	}
	if (in.Wait == nil || *in.Wait) && b.State == model.StateCreating {
		wctx, cancel := context.WithTimeout(ctx, createWaitTimeout)
		defer cancel()
		b, err = c.WaitDen(wctx, apiclient.NodeRef(n), b.ID, time.Second)
		if err != nil {
			return nil, nil, err
		}
	}
	res, err := jsonResult(viewOf(b, n))
	if err == nil {
		addLocalNote(ctx, t, res, "create_den", in.Node, n)
	}
	return res, nil, err
}

// imageMissingError names both ways to prepare a missing image: download (release) or build on the node.
func imageMissingError(err error, n *model.NodeSummary, kind model.DenKind, engine string) error {
	ref, engineArg, kindArg := model.CommandArg(apiclient.NodeRef(n), "<ref>"), model.CommandArg(engine, "<runtime>"), model.CommandArg(string(kind), "<kind>")
	cmd := "knoll image prepare " + kindArg
	if engine != n.DefaultEngine {
		cmd += " --runtime " + engineArg
	}
	cmd += " --node " + ref
	return fmt.Errorf("%w. Nothing was created. Prepare the image first, then create again. Two options: "+
		"download it (call prepare_node with node %q, runtime %q, images [%q], source \"release\"; or `%s --source release`), "+
		"or build it on the node, slower (the same with source \"build\"; or `%s --source build`). "+
		"Preparing needs the manage permission on the node: without it, ask a team manager", err, ref, engineArg, kindArg, cmd, cmd)
}

func prepareNode(ctx context.Context, c *apiclient.Client, in prepareInput) (*sdk.CallToolResult, any, error) {
	n, err := c.ResolveNode(ctx, in.Node, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	node := apiclient.NodeRef(n)
	req := model.PrepareRequest{Images: []model.DenKind{model.KindDesktop, model.KindShell}, Source: in.Source}
	if in.Images != nil {
		req.Images = make([]model.DenKind, len(in.Images))
		for i, k := range in.Images {
			req.Images[i] = model.DenKind(k)
		}
	}
	if in.Runtime != "" {
		req.Engine = &model.PrepareEngine{ID: in.Runtime, MakeDefault: n.DefaultEngine == ""}
	} else if n.DefaultEngine == "" {
		return nil, nil, fmt.Errorf("node %s has no default runtime: give runtime docker or builtin (call list_runtimes to see which one works)", n.Name)
	}
	res, err := c.Prepare(ctx, node, req)
	if err != nil {
		if in.Source != model.ImageSourceBuild && (apiclient.IsBadRequest(err) || apiclient.IsConflict(err)) && strings.Contains(err.Error(), "release") {
			return nil, nil, fmt.Errorf("%w. Ask the user whether to build the images on the node instead, then call prepare_node again with source \"build\"", err)
		}
		return nil, nil, err
	}
	jobs := res.Jobs
	if (in.Wait == nil || *in.Wait) && len(jobs) > 0 {
		ids := make([]string, len(jobs))
		for i, j := range jobs {
			ids[i] = j.ID
		}
		wctx, cancel := context.WithTimeout(ctx, prepareWaitTimeout)
		defer cancel()
		if got, _ := c.WaitJobs(wctx, node, ids, prepareInterval, nil); len(got) == len(ids) {
			jobs = got
		}
	}
	out, err := jsonResult(model.PrepareResponse{Jobs: jobs})
	if err != nil {
		return nil, nil, err
	}
	if len(jobs) == 0 {
		out.Content = append(out.Content, &sdk.TextContent{Text: "Nothing to do: the runtime and the images are ready."})
	}
	running := false
	for _, j := range jobs {
		running = running || !apiclient.JobEnded(j.State)
		out.IsError = out.IsError || j.State == model.JobFailed || j.State == model.JobCanceled
	}
	if running {
		out.Content = append(out.Content, &sdk.TextContent{Text: "Some jobs still run. Call list_jobs to follow them, or cancel_job to stop one."})
	}
	return out, nil, nil
}

type nodeJobs struct {
	NodeID   string      `json:"node_id"`
	NodeRef  string      `json:"node_ref"`
	NodeName string      `json:"node_name"`
	Jobs     []model.Job `json:"jobs"`
}

func listJobs(ctx context.Context, c *apiclient.Client, in nodeInput) (*sdk.CallToolResult, any, error) {
	out := []nodeJobs{}
	failed, err := perNode(ctx, c, in.Node, func(n model.NodeSummary) error {
		jobs, err := c.Jobs(ctx, apiclient.NodeRef(&n))
		if err != nil {
			return err
		}
		if jobs == nil {
			jobs = []model.Job{}
		}
		out = append(out, nodeJobs{NodeID: n.ID, NodeRef: apiclient.NodeRef(&n), NodeName: n.Name, Jobs: jobs})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return listResult(out, failed)
}

func cancelJob(ctx context.Context, c *apiclient.Client, in jobInput) (*sdk.CallToolResult, any, error) {
	n, err := c.ResolveNode(ctx, in.Node, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	j, err := c.CancelJob(ctx, apiclient.NodeRef(n), in.Job)
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(j)
	return res, nil, err
}

func deleteDen(ctx context.Context, c *apiclient.Client, in deleteInput) (*sdk.CallToolResult, any, error) {
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectDestroy)
	if err != nil {
		return nil, nil, err
	}
	if in.Forget {
		if err := c.ForgetDen(ctx, apiclient.NodeRef(n), b.ID); err != nil {
			return nil, nil, err
		}
		return textResult(fmt.Sprintf("Removed den %s (%s) on node %s from Knoll only. Its files are not deleted.", b.Name, b.ID, n.Name)), nil, nil
	}
	if err := c.DeleteDen(ctx, apiclient.NodeRef(n), b.ID); err != nil {
		return nil, nil, err
	}
	return textResult(fmt.Sprintf("Deleted den %s (%s) on node %s.", b.Name, b.ID, n.Name)), nil, nil
}

func startDen(ctx context.Context, c *apiclient.Client, in denInput) (*sdk.CallToolResult, any, error) {
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	b, err = c.StartDen(ctx, apiclient.NodeRef(n), b.ID)
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(viewOf(b, n))
	return res, nil, err
}

func stopDen(ctx context.Context, c *apiclient.Client, in denInput) (*sdk.CallToolResult, any, error) {
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectStop)
	if err != nil {
		return nil, nil, err
	}
	b, err = c.StopDen(ctx, apiclient.NodeRef(n), b.ID)
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(viewOf(b, n))
	return res, nil, err
}

func restartDen(ctx context.Context, c *apiclient.Client, in denInput) (*sdk.CallToolResult, any, error) {
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectStop)
	if err != nil {
		return nil, nil, err
	}
	b, err = c.RestartDen(ctx, apiclient.NodeRef(n), b.ID)
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(viewOf(b, n))
	return res, nil, err
}

func setDeleteOnStop(ctx context.Context, c *apiclient.Client, in deleteOnStopInput) (*sdk.CallToolResult, any, error) {
	eff := apiclient.EffectOther
	if in.DeleteOnStop {
		eff = apiclient.EffectDestroy
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, eff)
	if err != nil {
		return nil, nil, err
	}
	b, err = c.SetDeleteOnStop(ctx, apiclient.NodeRef(n), b.ID, in.DeleteOnStop)
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(viewOf(b, n))
	return res, nil, err
}

func exec(ctx context.Context, c *apiclient.Client, in execInput) (*sdk.CallToolResult, any, error) {
	if (len(in.Command) == 0) == (in.Script == "") {
		return nil, nil, errors.New("give exactly one of command or script")
	}
	timeout := in.TimeoutSec
	if timeout <= 0 {
		timeout = defaultExecTimeout
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectSend)
	if err != nil {
		return nil, nil, err
	}
	r, err := c.Exec(ctx, apiclient.NodeRef(n), b.ID, model.ExecRequest{
		Cmd: in.Command, Shell: in.Script, Stdin: in.Stdin, Workdir: in.Workdir,
		Env: in.Env, User: in.User, TimeoutSec: timeout,
	})
	if err != nil {
		return nil, nil, err
	}
	return textResult(formatExec(r, timeout)), nil, nil
}

func formatExec(r *model.ExecResult, timeout int) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "exit_code: %d\n", r.ExitCode)
	if r.TimedOut {
		fmt.Fprintf(&sb, "timed_out: true (killed after %d s)\n", timeout)
	}
	fmt.Fprintf(&sb, "duration_ms: %d\n", r.DurationMS)
	sb.WriteString("--- stdout ---\n")
	sb.WriteString(clip(r.Stdout))
	sb.WriteString("\n--- stderr ---\n")
	sb.WriteString(clip(r.Stderr))
	return sb.String()
}

// clip keeps the head and the tail of a long output; the tail usually holds the error.
func clip(s string) string {
	if len(s) <= maxOutputBytes {
		return s
	}
	head, tail := maxOutputBytes/4, maxOutputBytes*3/4
	h := strings.ToValidUTF8(s[:head], "")
	tl := strings.ToValidUTF8(s[len(s)-tail:], "")
	return fmt.Sprintf("%s\n[... %d bytes cut ...]\n%s", h, len(s)-head-tail, tl)
}

func readFile(ctx context.Context, c *apiclient.Client, in readFileInput) (*sdk.CallToolResult, any, error) {
	if !strings.HasPrefix(in.Path, "/") {
		return nil, nil, fmt.Errorf("path %q is not absolute", in.Path)
	}
	limit := in.MaxBytes
	if limit <= 0 {
		limit = defaultReadMax
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	rc, err := c.OpenFile(ctx, apiclient.NodeRef(n), b.ID, in.Path, in.AsRoot)
	if err != nil {
		return nil, nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, int64(limit)+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", in.Path, err)
	}
	if len(data) > limit {
		return nil, nil, fmt.Errorf("%s is larger than %d bytes: raise max_bytes, or use exec with head, tail or grep", in.Path, limit)
	}
	switch ct := http.DetectContentType(data); ct {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return &sdk.CallToolResult{Content: []sdk.Content{
			&sdk.ImageContent{Data: data, MIMEType: ct},
			&sdk.TextContent{Text: fmt.Sprintf("%s: %s, %d bytes", in.Path, ct, len(data))},
		}}, nil, nil
	}
	if utf8.Valid(data) {
		return textResult(string(data)), nil, nil
	}
	return textResult(fmt.Sprintf("%s is binary (%d bytes), base64:\n%s", in.Path, len(data), base64.StdEncoding.EncodeToString(data))), nil, nil
}

func writeFile(ctx context.Context, c *apiclient.Client, in writeFileInput) (*sdk.CallToolResult, any, error) {
	if !strings.HasPrefix(in.Path, "/") {
		return nil, nil, fmt.Errorf("path %q is not absolute", in.Path)
	}
	data := []byte(in.Content)
	if in.Base64 {
		dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.Content))
		if err != nil {
			return nil, nil, fmt.Errorf("content is not valid base64: %w", err)
		}
		data = dec
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectSend)
	if err != nil {
		return nil, nil, err
	}
	if err := c.WriteFile(ctx, apiclient.NodeRef(n), b.ID, in.Path, bytes.NewReader(data), int64(len(data)), in.AsRoot); err != nil {
		return nil, nil, err
	}
	return textResult(fmt.Sprintf("Wrote %d bytes to %s.", len(data), in.Path)), nil, nil
}

func screenshot(ctx context.Context, c *apiclient.Client, in screenshotInput) (*sdk.CallToolResult, any, error) {
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	data, err := c.Screenshot(ctx, apiclient.NodeRef(n), b.ID)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, nil, fmt.Errorf("screenshot is not a valid PNG: %w", err)
	}
	msg := fmt.Sprintf("Screenshot of den %s: %dx%d pixels. Use these pixel coordinates for click, move_mouse, drag and scroll; (0,0) is the top-left corner.", b.Name, cfg.Width, cfg.Height)
	if in.SaveOnNodeDir != "" {
		saved, err := c.SaveScreenshot(ctx, apiclient.NodeRef(n), b.ID, model.ScreenshotSaveRequest{Dir: in.SaveOnNodeDir})
		if err != nil {
			return nil, nil, folderError(ctx, c, n, in.SaveOnNodeDir, err)
		}
		msg += fmt.Sprintf(" Saved on node %s: %s.", n.Name, saved.Path)
	}
	return &sdk.CallToolResult{Content: []sdk.Content{
		&sdk.ImageContent{Data: data, MIMEType: "image/png"},
		&sdk.TextContent{Text: msg},
	}}, nil, nil
}

func input(ctx context.Context, c *apiclient.Client, node, den string, req model.InputRequest, done string) (*sdk.CallToolResult, any, error) {
	n, b, err := c.FindDen(ctx, node, den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	res, err := c.Input(ctx, apiclient.NodeRef(n), b.ID, req)
	if err != nil {
		return nil, nil, err
	}
	if res.Mode != "" && res.Final != nil {
		done += " " + res.MotionNote(req.Motion)
	}
	return textResult(done + "."), nil, nil
}

func click(ctx context.Context, c *apiclient.Client, in clickInput) (*sdk.CallToolResult, any, error) {
	button := in.Button
	if button == "" {
		button = "left"
	}
	return input(ctx, c, in.Node, in.Den, model.InputRequest{Action: model.InputClick, X: in.X, Y: in.Y, Button: button, Motion: in.Motion},
		fmt.Sprintf("Clicked %s at (%d, %d)", button, in.X, in.Y))
}

func doubleClick(ctx context.Context, c *apiclient.Client, in pointInput) (*sdk.CallToolResult, any, error) {
	return input(ctx, c, in.Node, in.Den, model.InputRequest{Action: model.InputDoubleClick, X: in.X, Y: in.Y, Motion: in.Motion},
		fmt.Sprintf("Double-clicked at (%d, %d)", in.X, in.Y))
}

func moveMouse(ctx context.Context, c *apiclient.Client, in pointInput) (*sdk.CallToolResult, any, error) {
	return input(ctx, c, in.Node, in.Den, model.InputRequest{Action: model.InputMove, X: in.X, Y: in.Y, Motion: in.Motion},
		fmt.Sprintf("Moved the mouse to (%d, %d)", in.X, in.Y))
}

func drag(ctx context.Context, c *apiclient.Client, in dragInput) (*sdk.CallToolResult, any, error) {
	button := in.Button
	if button == "" {
		button = "left"
	}
	req := model.InputRequest{Action: model.InputDrag, X: in.FromX, Y: in.FromY, ToX: in.ToX, ToY: in.ToY, Button: button, Motion: in.Motion}
	return input(ctx, c, in.Node, in.Den, req, fmt.Sprintf("Dragged from (%d, %d) to (%d, %d)", in.FromX, in.FromY, in.ToX, in.ToY))
}

func typeText(ctx context.Context, c *apiclient.Client, in typeInput) (*sdk.CallToolResult, any, error) {
	if in.Text == "" {
		return nil, nil, errors.New("text is empty")
	}
	req := model.InputRequest{Action: model.InputType, Text: in.Text, Typing: in.Typing}
	return typed(ctx, c, in.Node, in.Den, req, fmt.Sprintf("Typed %d characters", utf8.RuneCountInString(in.Text)))
}

func pressKeys(ctx context.Context, c *apiclient.Client, in keysInput) (*sdk.CallToolResult, any, error) {
	keys := strings.TrimSpace(in.Keys)
	if keys == "" {
		return nil, nil, errors.New("keys is empty")
	}
	return typed(ctx, c, in.Node, in.Den, model.InputRequest{Action: model.InputKey, Keys: keys, Typing: in.Typing}, "Pressed "+keys)
}

// typed sends a type or key action and says how long it took.
func typed(ctx context.Context, c *apiclient.Client, node, den string, req model.InputRequest, done string) (*sdk.CallToolResult, any, error) {
	n, b, err := c.FindDen(ctx, node, den, apiclient.EffectSend)
	if err != nil {
		return nil, nil, err
	}
	res, err := c.Input(ctx, apiclient.NodeRef(n), b.ID, req)
	if err != nil {
		return nil, nil, err
	}
	if res.Mode != "" {
		done += fmt.Sprintf(" in %.1f s (typing %s)", float64(res.DurationMS)/1000, res.Mode)
	}
	return textResult(done + "."), nil, nil
}

// typingSchema documents the typing object of type_text (text) and press_keys. Defaults stay in the
// descriptions: the SDK fills schema defaults in, and the fields of one mode are errors in another.
func typingSchema(props map[string]*jsonschema.Schema, text bool) {
	t := props["typing"]
	t.AdditionalProperties = &jsonschema.Schema{Not: &jsonschema.Schema{}}
	p := t.Properties
	p["mode"].Description = "immediate (default): 12 ms per key. fixed: the same wait after each key. human: a random wait after each key"
	if text {
		p["mode"].Description += ", and a longer one before a rare symbol such as & or ^"
	}
	p["mode"].Description += "."
	p["mode"].Enum = enum(model.TypingImmediate, model.TypingFixed, model.TypingHuman)
	ms := func(name, desc string, lo, hi, def int) {
		p[name].Description = fmt.Sprintf("%s Milliseconds, %d to %d, default %d.", desc, lo, hi, def)
		p[name].Minimum, p[name].Maximum = new(float64(lo)), new(float64(hi))
	}
	ms("delay_ms", "fixed: the wait after each key.", 1, model.MaxTypingDelayMS, model.DefaultTypingDelayMS)
	ms("min_ms", "human: the shortest wait after a key.", 1, model.MaxTypingDelayMS, model.DefaultTypingMinMS)
	ms("max_ms", "human: the longest wait after a key.", 1, model.MaxTypingDelayMS, model.DefaultTypingMaxMS)
	if text {
		ms("pause_ms", "human: the longest extra pause after a blank or a punctuation character. 0: no pauses.", 0, model.MaxTypingPauseMS, model.DefaultTypingPauseMS)
	} else {
		delete(p, "pause_ms")
	}
}

// motionSchema documents the motion object of click, double_click, move_mouse and drag. Defaults stay in the
// descriptions, as in typingSchema.
func motionSchema(props map[string]*jsonschema.Schema) {
	m := props["motion"]
	m.AdditionalProperties = &jsonschema.Schema{Not: &jsonschema.Schema{}}
	p := m.Properties
	p["mode"].Description = "instant (default): one jump. linear: a straight line at a constant speed. linear-ease: a straight line that speeds up, then slows down. " +
		"human: a curved path with a bell-shaped speed, a small tremor and sometimes a small overshoot and correction, like a hand; each move varies."
	p["mode"].Enum = enum(model.MotionInstant, model.MotionLinear, model.MotionLinearEase, model.MotionHuman)
	p["duration_ms"].Description = fmt.Sprintf("Time of the move in milliseconds, %d to %d. Default: linear %d, linear-ease %d, human %d. "+
		"human: the mean time of a move of about 400 px; each move takes 0.6 to 1.4 times it.", model.MinMotionDurationMS, model.MaxMotionDurationMS,
		model.DefaultLinearDurationMS, model.DefaultLinearEaseDurationMS, model.DefaultHumanDurationMS)
	p["duration_ms"].Minimum, p["duration_ms"].Maximum = new(float64(model.MinMotionDurationMS)), new(float64(model.MaxMotionDurationMS))
	p["steps_per_sec"].Description = fmt.Sprintf("Pointer positions a second, %d to %d, default %d. The node lowers it when the den cannot follow.",
		model.MinMotionStepsPerSec, model.MaxMotionStepsPerSec, model.DefaultMotionStepsPerSec)
	p["steps_per_sec"].Minimum, p["steps_per_sec"].Maximum = new(float64(model.MinMotionStepsPerSec)), new(float64(model.MaxMotionStepsPerSec))
	human := func(name, desc string, hi, def float64) {
		p[name].Description = fmt.Sprintf("human: %s 0 to %g, default %g. Each move varies it at random.", desc, hi, def)
		p[name].Minimum, p[name].Maximum = new(0.0), new(hi)
	}
	human("curvature", "the bend of the path.", 1, model.DefaultMotionCurvature)
	human("jitter_px", "the hand tremor in pixels.", model.MaxMotionJitterPX, model.DefaultMotionJitterPX)
	human("speed_variance", "how much the time changes from move to move.", 1, model.DefaultMotionSpeedVariance)
	human("precision", "1 never overshoots; lower values overshoot more often and further, then correct. The click is always exactly on the target.", 1, model.DefaultMotionPrecision)
}

func scroll(ctx context.Context, c *apiclient.Client, in scrollInput) (*sdk.CallToolResult, any, error) {
	amount := in.Amount
	if amount <= 0 {
		amount = 3
	}
	req := model.InputRequest{Action: model.InputScroll, X: in.X, Y: in.Y}
	switch in.Direction {
	case "down":
		req.DY = amount
	case "up":
		req.DY = -amount
	case "right":
		req.DX = amount
	case "left":
		req.DX = -amount
	default:
		return nil, nil, fmt.Errorf("direction %q: use up, down, left or right", in.Direction)
	}
	return input(ctx, c, in.Node, in.Den, req,
		fmt.Sprintf("Scrolled %s %d clicks at (%d, %d)", in.Direction, amount, in.X, in.Y))
}

func wait(ctx context.Context, _ *sdk.CallToolRequest, in waitInput) (*sdk.CallToolResult, any, error) {
	if in.Seconds < 0 || in.Seconds > maxWaitSeconds {
		return nil, nil, fmt.Errorf("seconds must be between 0 and %d", maxWaitSeconds)
	}
	timer := time.NewTimer(time.Duration(in.Seconds * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-timer.C:
	}
	return textResult(fmt.Sprintf("Waited %g seconds.", in.Seconds)), nil, nil
}
