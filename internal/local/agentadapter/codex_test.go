package agentadapter

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func TestReverseRequestCanIssueNestedCall(t *testing.T) {
	clientSide, peer := net.Pipe()
	defer peer.Close()
	_ = peer.SetDeadline(time.Now().Add(4 * time.Second))
	var client *Client
	client = New(t.Context(), clientSide, clientSide, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		var reply string
		err := client.Call(ctx, "nested", nil, &reply)
		return reply, err
	}, nil)
	defer client.Close()
	done := make(chan error, 1)
	go func() {
		reader := bufio.NewReader(peer)
		decode := func() (frame, error) {
			var f frame
			line, err := reader.ReadBytes('\n')
			if err == nil {
				err = json.Unmarshal(line, &f)
			}
			return f, err
		}
		initial, err := decode()
		if err != nil {
			done <- err
			return
		}
		_, err = io.WriteString(peer, `{"id":"tool","method":"reverse"}`+"\n")
		if err != nil {
			done <- err
			return
		}
		nested, err := decode()
		if err != nil {
			done <- err
			return
		}
		_, err = fmt.Fprintf(peer, `{"id":%s,"result":"nested reply"}`+"\n", nested.ID)
		if err != nil {
			done <- err
			return
		}
		reversed, err := decode()
		if err != nil {
			done <- err
			return
		}
		if string(reversed.ID) != `"tool"` || string(reversed.Result) != `"nested reply"` {
			done <- fmt.Errorf("unexpected reverse answer: %+v", reversed)
			return
		}
		_, err = fmt.Fprintf(peer, `{"id":%s,"result":"outer reply"}`+"\n", initial.ID)
		done <- err
	}()
	var result string
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if err := client.Call(ctx, "outer", nil, &result); err != nil || result != "outer reply" {
		t.Fatalf("outer call: %q, %v", result, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestMalformedFramesCloseTransport(t *testing.T) {
	for name, raw := range map[string][]byte{
		"oversized":    append(make([]byte, FrameLimit+1), '\n'),
		"invalid UTF8": {0xff, '\n'},
		"half frame":   []byte(`{"id":1`),
		"invalid ID":   []byte("{\"id\":true,\"result\":1}\n"),
	} {
		t.Run(name, func(t *testing.T) {
			ours, peer := net.Pipe()
			client := New(t.Context(), ours, ours, nil, nil)
			defer client.Close()
			go func() { defer peer.Close(); peer.Write(raw) }()
			select {
			case <-client.Done():
			case <-time.After(3 * time.Second):
				t.Fatal("transport stayed open")
			}
		})
	}
}
