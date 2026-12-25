package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/recording"
)

type startRecordingInput struct {
	Node           string  `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den            string  `json:"den" jsonschema:"Den id or name of a running desktop den."`
	Where          string  `json:"where,omitempty" jsonschema:"node (default): the node writes the file on its host and goes on without this session. local: the local Knoll writes the file on the user's machine; it needs the Knoll app or knoll serve on that machine."`
	Dir            string  `json:"dir,omitempty" jsonschema:"where node: folder on the node host, inside the node's record folders. Default: the node's recordings folder of the den."`
	Path           string  `json:"path,omitempty" jsonschema:"where local: absolute file path, or a folder that ends in /, on the user's machine. ~/ is the home folder. Default: Movies/Knoll (macOS) or Videos/Knoll in the home folder."`
	Name           string  `json:"name,omitempty" jsonschema:"File name without extension; may use {den}, {date} and {time}. Default {den}-{date}-{time}."`
	Format         string  `json:"format,omitempty" jsonschema:"mp4 (H.264, default) or webm (VP9)."`
	FPS            int     `json:"fps,omitempty" jsonschema:"Frames per second, 1-30 (default 15)."`
	Scale          float64 `json:"scale,omitempty" jsonschema:"Picture scale, 0.25-1 (default 1)."`
	MaxDurationSec int64   `json:"max_duration_sec,omitempty" jsonschema:"Optional: stop after this many seconds. Default: no limit, the recording runs until stop_recording."`
}

type recordingInput struct {
	Node      string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den       string `json:"den" jsonschema:"Den id or name."`
	Recording string `json:"recording" jsonschema:"Recording id (rec_...), from start_recording or list_recordings."`
}

func registerRecording(s *sdk.Server, src ClientSource) {
	sdk.AddTool(s, &sdk.Tool{
		Name: "start_recording",
		Description: "Start a screen recording (video, no audio) of a desktop den. Returns the recording with its id and file path. " +
			"It runs until stop_recording, max_duration_sec, or the end of the den. " +
			"where node writes the file on the node host; where local writes it on the user's machine.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
		InputSchema: schema[startRecordingInput](func(p map[string]*jsonschema.Schema) {
			p["where"].Enum = enum(model.RecordOnNode, model.RecordLocal)
			p["format"].Enum = enum(model.RecordFormatMP4, model.RecordFormatWebM)
			p["fps"].Minimum, p["fps"].Maximum = new(0.0), new(float64(model.RecordFPSMax))
			p["scale"].Minimum, p["scale"].Maximum = new(0.0), new(1.0)
			p["max_duration_sec"].Minimum = new(0.0)
		}),
	}, bindTarget(src, startRecording))

	sdk.AddTool(s, &sdk.Tool{
		Name:        "stop_recording",
		Description: "Stop a recording of a den and wait until its file is complete. Returns the recording with its file path, size and duration.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}, bindTarget(src, stopRecording))

	sdk.AddTool(s, &sdk.Tool{
		Name: "list_recordings",
		Description: "List the recordings of a den, newest first: where (node or local), state, file path, size and duration. " +
			"Local recordings show only when this server talks to the local Knoll.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}, bindTarget(src, listRecordings))
}

// folderError adds the record folders of the node to a 403 of a node folder.
// It formats err with %s so explain does not add the role advice.
func folderError(ctx context.Context, c *apiclient.Client, n *model.NodeSummary, dir string, err error) error {
	if !apiclient.IsForbidden(err) || dir == "" {
		return err
	}
	f, ferr := c.RecordFolders(ctx, apiclient.NodeRef(n))
	if ferr != nil {
		return err
	}
	return fmt.Errorf("%s. Node %s writes only into %s and their subfolders: use one of them, or leave the folder out for the default",
		err, n.Name, strings.Join(append([]string{f.Default}, f.Allowed...), ", "))
}

func startRecording(ctx context.Context, t *apiclient.Target, in startRecordingInput) (*sdk.CallToolResult, any, error) {
	opts := model.RecordOptions{Format: in.Format, FPS: in.FPS, Scale: in.Scale, MaxDurationSec: in.MaxDurationSec}
	c := t.Client
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	node := apiclient.NodeRef(n)
	var rec *model.Recording
	switch in.Where {
	case "", model.RecordOnNode:
		rec, err = c.StartRecording(ctx, node, b.ID, model.RecordingRequest{RecordOptions: opts, Dir: in.Dir, Name: in.Name})
		err = folderError(ctx, c, n, in.Dir, err)
	case model.RecordLocal:
		if !t.LocalHub(ctx) {
			return nil, nil, errors.New("where local needs the local Knoll (the Knoll app or knoll serve on the user's machine). Use where node")
		}
		path, perr := localRecordingPath(ctx, c, in, b.Name)
		if perr != nil {
			return nil, nil, perr
		}
		rec, err = c.StartLocalRecording(ctx, model.LocalRecordingRequest{RecordOptions: opts, Node: node, Den: b.ID, Path: path})
	default:
		return nil, nil, fmt.Errorf("where %q: use node or local", in.Where)
	}
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(rec)
	if err != nil {
		return nil, nil, err
	}
	res.Content = append([]sdk.Content{&sdk.TextContent{Text: fmt.Sprintf(
		"Recording %s runs. It writes %s. Call stop_recording with recording %s to end it.", rec.ID, rec.Path, model.CommandArg(rec.ID, "<id>"))}}, res.Content...)
	return res, nil, nil
}

// localRecordingPath puts name into a local folder path: the local hub
// names files itself only with the default name.
func localRecordingPath(ctx context.Context, c *apiclient.Client, in startRecordingInput, den string) (string, error) {
	if in.Name == "" || in.Path != "" && !strings.HasSuffix(in.Path, "/") {
		return in.Path, nil
	}
	dir := in.Path
	if dir == "" {
		f, err := c.LocalFolders(ctx, "")
		if err != nil {
			return "", err
		}
		dir = f.Default + "/"
	}
	format := in.Format
	if format == "" {
		format = model.RecordFormatMP4
	}
	base, err := recording.FileName(in.Name, den, time.Now())
	if err != nil {
		return "", err
	}
	return dir + base + "." + format, nil
}

func stopRecording(ctx context.Context, t *apiclient.Target, in recordingInput) (*sdk.CallToolResult, any, error) {
	n, b, err := t.Client.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	// Local and node ids both start with rec_: look in the local list first.
	local, _ := t.DenLocalRecordings(ctx, n, b)
	var rec *model.Recording
	if slices.ContainsFunc(local, func(r model.Recording) bool { return r.ID == in.Recording }) {
		rec, err = t.Client.StopLocalRecording(ctx, in.Recording)
	} else {
		rec, err = t.Client.StopRecording(ctx, apiclient.NodeRef(n), b.ID, in.Recording)
	}
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(rec)
	return res, nil, err
}

func listRecordings(ctx context.Context, t *apiclient.Target, in denInput) (*sdk.CallToolResult, any, error) {
	n, b, err := t.Client.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	all, err := t.DenLocalRecordings(ctx, n, b)
	if err != nil {
		return nil, nil, err
	}
	onNode, err := t.Client.Recordings(ctx, apiclient.NodeRef(n), b.ID)
	if err != nil {
		return nil, nil, err
	}
	all = append(all, onNode...)
	slices.SortStableFunc(all, func(a, b model.Recording) int { return b.StartedAt.Compare(a.StartedAt) })
	if all == nil {
		all = []model.Recording{}
	}
	res, err := jsonResult(all)
	return res, nil, err
}
