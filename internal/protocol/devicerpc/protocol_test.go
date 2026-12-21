package devicerpc

import (
	"encoding/json"
	"testing"
	"time"
)

func TestDeviceFramesBindConnectionAndPolicy(t *testing.T) {
	pair := Pairing{Daemon: "device", Origin: "http://127.0.0.1:8788", Key: Nonce(), Google: true}
	client, server := Nonce(), Nonce()
	channel := pair.Channel(client, server)
	req := Request{ID: 1, Deadline: time.Now().Add(Timeout).UnixMilli(), Method: "approval", Approval: json.RawMessage(`{"action":"approve"}`)}
	frame, err := channel.EncodeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := channel.DecodeRequest(frame, 0); err != nil || got.ID != req.ID || got.Method != req.Method {
		t.Fatal("request round trip failed")
	}
	if _, err := channel.DecodeRequest(frame, req.ID); err == nil {
		t.Fatal("accepted replay")
	}
	if _, err := channel.DecodeResponse(frame); err == nil {
		t.Fatal("accepted reflected request")
	}
	other := pair
	other.Google = false
	wrongKey := pair
	wrongKey.Key = Nonce()
	for _, ch := range []*Channel{pair.Channel(Nonce(), server), pair.Channel(client, Nonce()), other.Channel(client, server), wrongKey.Channel(client, server)} {
		if _, err := ch.DecodeRequest(frame, 0); err == nil {
			t.Fatal("accepted frame outside paired connection")
		}
	}
	frame[len(frame)-1] ^= 1
	if _, err := channel.DecodeRequest(frame, 0); err == nil {
		t.Fatal("accepted modified request")
	}
}
