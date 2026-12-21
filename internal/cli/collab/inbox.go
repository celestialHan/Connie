package collab

import (
	"context"
	"maps"

	"connie/internal/serverapi"
)

// ConsumeInbox confirms only the complete items actually written to stdout.
// A failed write leaves the whole page unread. A failed confirmation can
// repeat an item but never consumes a later arrival.
func ConsumeInbox(ctx context.Context, cmd Request, newClient func(origin string) (*serverapi.HTTP, error), write func(out map[string]any) error) error {
	out, err := Execute(ctx, cmd, newClient)
	if err != nil {
		return err
	}
	if err := write(out); err != nil || cmd.Options["ack"] != "" {
		return err
	}
	ids := readItems(out)
	if len(ids) == 0 {
		return nil
	}
	ack := cmd
	ack.Options = maps.Clone(cmd.Options)
	delete(ack.Options, "item")
	delete(ack.Options, "after")
	ack.Options["ack"], ack.ackMore = ids[0], ids[1:]
	_, err = Execute(ctx, ack, newClient)
	return err
}

func readItems(out map[string]any) []string {
	rows, ok := out["items"].([]any)
	if !ok {
		rows = []any{out}
	}
	var ids []string
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		data, _ := entry["data"].(map[string]any)
		id, _ := data["work_id"].(string)
		if serverapi.ValidID(id) && data["detail_required"] != true && data["read"] != true {
			ids = append(ids, id)
		}
	}
	return ids
}
