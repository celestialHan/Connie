package model

// A read returns a page or a single item. An acknowledgement only returns
// state and item_id. Empty pages still carry [], cursor 0 and has_more false.
type InboxResponse struct {
	Items        []InboxItem `json:"items,omitzero"`
	Cursor       *int64      `json:"cursor,omitempty"`
	HasMore      *bool       `json:"has_more,omitempty"`
	Kind         string      `json:"kind,omitempty"`
	Data         *InboxData  `json:"data,omitempty"`
	State        string      `json:"state,omitempty"`
	Item         string      `json:"item_id,omitempty"`
	Instructions string      `json:"collaboration_instructions,omitempty"`
}

type InboxItem struct {
	Cursor int64     `json:"cursor"`
	Kind   string    `json:"kind"`
	Data   InboxData `json:"data"`
}

type InboxData struct {
	ID                string         `json:"work_id"`
	Space             string         `json:"space_id,omitempty"`
	Daemon            string         `json:"daemon_id,omitempty"`
	Worker            string         `json:"worker_id,omitempty"`
	InboxWorker       string         `json:"inbox_worker_id,omitempty"`
	CooperativeWorker string         `json:"cooperative_worker_id,omitempty"`
	Epoch             int64          `json:"membership_epoch,omitempty"`
	Kind              string         `json:"kind,omitempty"`
	CreatedAt         int64          `json:"created_at,omitempty"`
	DeliveryID        string         `json:"delivery_id,omitempty"`
	DeliveryState     string         `json:"delivery_state,omitempty"`
	SenderRole        string         `json:"sender_role,omitempty"`
	TargetRole        string         `json:"target_role,omitempty"`
	From              string         `json:"from,omitempty"`
	Item              string         `json:"item_id,omitempty"`
	MessageID         string         `json:"message_id,omitempty"`
	MentionMessageID  string         `json:"mention_message_id,omitempty"`
	ReplyID           string         `json:"reply_id,omitempty"`
	Text              string         `json:"text,omitempty"`
	ReplyTo           *MessageQuote  `json:"reply_to,omitempty"`
	Origin            *MessageOrigin `json:"origin,omitempty"`
	Images            []MessageImage `json:"images,omitzero"`
	TaskID            string         `json:"task_id,omitempty"`
	Task              *TaskContext   `json:"task,omitempty"`
	Instruction       string         `json:"instruction,omitempty"`
	Reason            string         `json:"reason,omitempty"`
	State             string         `json:"state,omitempty"`
	Read              *bool          `json:"read,omitempty"`
	DetailRequired    bool           `json:"detail_required,omitempty"`
}

type MessageQuote struct {
	Cursor int64  `json:"cursor"`
	Text   string `json:"text"`
}

type MessageOrigin struct {
	Channel      string           `json:"channel"`
	ChatID       string           `json:"chat_id"`
	ChatType     string           `json:"chat_type"`
	MessageID    string           `json:"message_id"`
	SenderID     string           `json:"sender_id,omitempty"`
	SenderOpenID string           `json:"sender_open_id,omitempty"`
	ChatName     string           `json:"chat_name,omitempty"`
	SenderName   string           `json:"sender_display_name,omitempty"`
	Topic        string           `json:"topic_title,omitempty"`
	ThreadID     string           `json:"thread_id,omitempty"`
	RootID       string           `json:"root_id,omitempty"`
	ParentID     string           `json:"parent_id,omitempty"`
	CreateTime   string           `json:"create_time,omitempty"`
	Mentions     []MessageMention `json:"mentions,omitzero"`
	Quote        *OriginQuote     `json:"quote,omitempty"`
}

type MessageMention struct {
	Key    string `json:"key"`
	ID     string `json:"id,omitempty"`
	OpenID string `json:"open_id,omitempty"`
	Name   string `json:"display_name,omitempty"`
}

type OriginQuote struct {
	MessageID  string `json:"message_id"`
	Status     string `json:"status"`
	SenderName string `json:"sender_display_name,omitempty"`
	Excerpt    string `json:"text_excerpt,omitempty"`
}
