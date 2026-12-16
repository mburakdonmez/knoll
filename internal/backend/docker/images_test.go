package docker

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/backend"
)

func TestReadMessagesBuild(t *testing.T) {
	stream := `{"stream":"Step 1/3 : FROM debian:13-slim\n"}
{"status":"Pulling from library/debian","id":"13-slim"}
{"status":"Downloading","progressDetail":{"current":1024,"total":4096},"id":"a1b2c3"}
{"stream":" ---\u003e 5f3e\n"}
{"stream":"Step 2/3 : RUN apt-get update\n"}
{"aux":{"ID":"sha256:abc"}}
{"stream":"Successfully tagged knoll/shell:x\n"}
`
	var got []backend.ImageProgress
	last, err := readMessages(context.Background(), strings.NewReader(stream), func(p backend.ImageProgress) { got = append(got, p) })
	if err != nil {
		t.Fatal(err)
	}
	want := []backend.ImageProgress{
		{Status: "Step 1/3 : FROM debian:13-slim"},
		{ID: "13-slim", Status: "Pulling from library/debian"},
		{ID: "a1b2c3", Status: "Downloading", Current: 1024, Total: 4096},
		{Status: "---> 5f3e"},
		{Status: "Step 2/3 : RUN apt-get update"},
		{Status: "Successfully tagged knoll/shell:x"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("messages\n got %+v\nwant %+v", got, want)
	}
	if last != "Successfully tagged knoll/shell:x" {
		t.Fatalf("last %q", last)
	}
}

func TestReadMessagesError(t *testing.T) {
	stream := `{"status":"Loading layer","progressDetail":{"current":10,"total":20},"id":"abc"}
{"errorDetail":{"message":"unexpected EOF"},"error":"unexpected EOF"}
`
	n := 0
	_, err := readMessages(context.Background(), strings.NewReader(stream), func(backend.ImageProgress) { n++ })
	if err == nil || err.Error() != "unexpected EOF" {
		t.Fatalf("err %v", err)
	}
	if n != 1 {
		t.Fatalf("%d messages before the error, want 1", n)
	}
}

func TestReadMessagesBadJSON(t *testing.T) {
	if _, err := readMessages(context.Background(), strings.NewReader(`{"stream":`), nil); err == nil {
		t.Fatal("want an error for a cut stream")
	}
}
