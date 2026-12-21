package worker

import (
	"encoding/json"
	"reflect"
	"testing"

	"connie/internal/daemon/model"
	"connie/internal/serverapi"
)

func TestWorkerInboxPreservesCLIResponseShapes(t *testing.T) {
	for _, raw := range []string{
		`{"cursor":0,"items":[],"has_more":false}`,
		`{"cursor":11,"items":[{"cursor":11,"kind":"message","data":{"work_id":"note","read":false,"text":"hello","reply_to":{"cursor":4,"text":"question"}}}],"has_more":true}`,
		`{"cursor":2,"kind":"task","data":{"work_id":"item","detail_required":true},"collaboration_instructions":"guide"}`,
		`{"state":"read","item_id":"note"}`,
	} {
		var input object
		if err := json.Unmarshal([]byte(raw), &input); err != nil {
			t.Fatal(err)
		}
		response, err := serverapi.DecodeResponse[model.InboxResponse](input, nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		var output object
		if err := json.Unmarshal(body, &output); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(input, output) {
			t.Errorf("got %s, want %s", body, raw)
		}
	}
}
