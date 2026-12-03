package dal

import (
	"context"
	"database/sql"
	"encoding/json"

	"connie/internal/server/model"
)

func DeleteIMBinding(tx *sql.Tx, space string) error {
	_, err := tx.Exec("DELETE FROM collab_space_im WHERE space_id=?", space)
	return err
}

func IMProjectBinding(tx *sql.Tx, space string) *sql.Row {
	return tx.QueryRow("SELECT data FROM collab_space_im WHERE space_id=?", space)
}

func IMChatInUse(tx *sql.Tx, b model.IMBinding) (bool, error) {
	var used bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_space_im WHERE provider=? AND bot_id=? AND chat_id=? AND space_id!=?)`,
		b.Provider, b.BotID, b.ChatID, b.SpaceID).Scan(&used)
	return used, err
}

func SaveIMBinding(tx *sql.Tx, b model.IMBinding, data []byte) error {
	_, err := tx.Exec(`INSERT INTO collab_space_im(space_id,provider,bot_id,chat_id,revision,data) VALUES(?,?,?,?,?,?)
 ON CONFLICT(space_id) DO UPDATE SET provider=excluded.provider,bot_id=excluded.bot_id,chat_id=excluded.chat_id,
 revision=excluded.revision,data=excluded.data WHERE collab_space_im.data!=excluded.data`,
		b.SpaceID, b.Provider, b.BotID, b.ChatID, b.Revision, string(data))
	return err
}

type OwnedIMBinding struct {
	model.IMBinding
	Owner string
}

func IMBindings(ctx context.Context, db *sql.DB, channel string) ([]OwnedIMBinding, error) {
	rows, err := db.QueryContext(ctx, `SELECT im.space_id,im.revision,im.data,json_extract(sp.data,'$.owner_id')
 FROM collab_space_im im JOIN collab_space sp ON sp.id=im.space_id WHERE im.provider=? AND json_extract(sp.data,'$.deleted_at') IS NULL`, channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bindings []OwnedIMBinding
	for rows.Next() {
		var b OwnedIMBinding
		var raw string
		if err := rows.Scan(&b.SpaceID, &b.Revision, &raw, &b.Owner); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &b.IMBinding); err != nil {
			return nil, err
		}
		bindings = append(bindings, b)
	}
	return bindings, rows.Err()
}

func IMBindingActive(ctx context.Context, db *sql.DB, b model.IMBinding) (bool, error) {
	var active bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM collab_space_im WHERE space_id=? AND provider=? AND revision=?)`,
		b.SpaceID, b.Provider, b.Revision).Scan(&active)
	return active, err
}

func IMLookupBinding(tx *sql.Tx, b model.IMBinding) *sql.Row {
	return tx.QueryRow(`SELECT data FROM collab_space_im WHERE space_id=? AND provider=? AND revision=?`, b.SpaceID, b.Provider, b.Revision)
}
