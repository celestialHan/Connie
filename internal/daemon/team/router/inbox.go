package router

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/prompt"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
	"connie/internal/daemon/team/internal/shared"
	"connie/internal/serverapi"
)

func (d *Router) HandleInboxEvent(ctx context.Context, w model.Event) (shared.Delivery, error) {
	if w.Kind == "project_finished" {
		return shared.Delivery{Kind: shared.RetireRouter}, nil
	}
	if shared.WakesRouter(w) {
		return shared.Delivery{}, d.wake(ctx, w)
	}
	message := w.Kind == "message" && w.TargetRole == "router"
	var review string
	var err error
	if message && w.Approval != "" && w.Notification {
		review, err = d.approvalReminder(w)
		if err != nil {
			return shared.Delivery{}, err
		}
		if review == "" {
			return shared.Delivery{Kind: shared.Unsupported}, nil
		}
	}
	// External messages require a final reply. Mock input only acknowledges delivery.
	if message && len(w.Origin) != 0 && d.Mode != "real" {
		return shared.Delivery{Kind: shared.Unsupported}, nil
	}
	target, found, err := d.Store.GetExecution(store.Router, w.Space)
	if err != nil || !found || target.State != "running" || target.CredentialPending || target.PendingStartSeq != 0 {
		return shared.Delivery{}, err
	}
	spec := target.Spec
	spec.Credential, spec.Worker = "", target.Worker
	// Older membership events have only pre-rendered text, without a session name.
	input := runtime.Input{Text: w.Text}
	var summary shared.Summary
	if review == "" && routerInput(&w) {
		if d.Host.DeferReminder(spec) {
			return shared.Delivery{}, nil
		}
		summary, err = auth.WithRouterCredential(ctx, d.Client, target.Space, target.Claim, func(token string) (shared.Summary, error) {
			return d.Summary(ctx, token, w.Space, "", w.ID)
		})
		if err != nil {
			return shared.Delivery{}, err
		}
		if !summary.Unread {
			if !pmoMessage(&w) || !summary.ReplyPending || w.RemindAt > 0 {
				return shared.Delivery{}, d.MarkRead(w)
			}
			// A previous turn read this message without answering it. Give
			// it its own reply binding, independent of the next unread page.
			summary = shared.Summary{}
		}
	}
	if message && !w.Notification && len(w.Images) > 0 {
		input.Images, err = loadImages(ctx, d.Client, &w)
		if err != nil {
			return shared.Delivery{}, err
		}
	}
	switch {
	case review != "":
		spec.ApprovalReview, input.Text = w.Approval, review
	case w.Kind == "worker_joined" && w.SessionName != "":
		input.Text = prompt.WorkerJoined(w.SessionName, w.Worker, w.AgentType)
	case w.Kind == "worker_removed" && w.SessionName != "":
		input.Text = prompt.WorkerRemoved(w.SessionName, w.Worker)
	case routerInput(&w):
		input.Text = d.routerReminder(&w, &spec, summary.Count)
	}
	delivery := shared.NewDirectDelivery(d.Host, w, spec, input)
	delivery.FirstUnread = summary.First
	return delivery, nil
}

func loadImages(ctx context.Context, d *auth.Client, w *model.Event) ([]runtime.Image, error) {
	if len(w.Images) > 4 {
		return nil, errors.New("too many message images")
	}
	images := make([]runtime.Image, 0, len(w.Images))
	total := 0
	for _, image := range w.Images {
		total += image.Size
		if image.Size <= 0 || image.Size > auth.DetailLimit || total > 8<<20 {
			return nil, errors.New("invalid message image size")
		}
		path := serverapi.Route("spaces", w.Space, "messages", w.ID, "images", image.ID)
		payload, err := d.HTTP.GetBytes(ctx, path, d.Token, image.Size)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(payload)
		if len(payload) != image.Size || hex.EncodeToString(sum[:]) != image.Hash || http.DetectContentType(payload) != image.MediaType {
			return nil, errors.New("message image failed verification")
		}
		images = append(images, runtime.Image{MediaType: image.MediaType, Bytes: payload})
	}
	return images, nil
}

func routerInput(e *model.Event) bool {
	switch e.Kind {
	case "question", "worker_ready", "result_available":
		return true
	case "message", "reply":
		return e.TargetRole == "router"
	}
	return false
}

func deliveryHeader(w *model.Event, sender string) string {
	return prompt.DeliveryHeader(w.Space, w.Kind, w.ID, sender, cmp.Or(w.TaskData.ID, w.Task), w.Reference)
}

func pmoMessage(w *model.Event) bool {
	return w.Kind == "message" && w.TargetRole == "router" && !w.Notification && w.MessageID != "" && w.MessageID == w.ID
}

// routerReminder links a Router turn to its source. Only a direct user message
// may request automatic writeback to the main conversation.
func (d *Router) routerReminder(w *model.Event, spec *model.Spec, count int) string {
	spec.InboxItem = cmp.Or(w.SourceItem, w.ID)

	sender, route := "Connie", prompt.Instruction("deliveries.router-context")
	switch {
	case w.Kind == "worker_ready":
		spec.InboxItem = w.SourceItem
		route = prompt.Instruction("deliveries.router-ready")
		if w.SourceItem != "" {
			route += " Source item=" + w.SourceItem + "."
		}
	case pmoMessage(w):
		spec.ReplyMessageID = w.MessageID
		sender, route = "user", prompt.Instruction("deliveries.router-user")
		if len(w.Origin) > 0 || len(w.ReplyTo) > 0 {
			route += " " + prompt.Instruction("deliveries.router-quote")
		}
	case w.Kind == "question":
		sender, route = "worker/"+w.Worker, prompt.Instruction("deliveries.router-question")
	case w.Kind == "message" && w.Worker != "" && !w.Notification:
		sender, route = "worker/"+w.Worker, prompt.Instruction("deliveries.router-worker")
	case w.Kind == "reply":
		sender, route = "user", prompt.Instruction("deliveries.router-decision")
	case w.Kind == "result_available":
		route = strings.ReplaceAll(prompt.Instruction("deliveries.router-result"), "{{item}}", w.ID)
	}
	if count > 1 {
		route += " " + prompt.Instruction("deliveries.router-batch")
	}
	header := deliveryHeader(w, sender)
	if count == 0 && pmoMessage(w) {
		return header + " Already read, awaiting reply. Retrieve with connie inbox --item " + w.ID + ". " + route
	}
	return header + " " + prompt.InboxReminder(count, "connie inbox") + " " + route
}

func (d *Router) approvalReminder(w model.Event) (string, error) {
	rt, ok := d.Host.(managed.ApprovalReviewer)
	if !ok {
		return "", nil
	}
	approval, pending := rt.WorkerApprovalForReview(w.Space, w.Approval)
	if !pending || approval.Worker != w.Worker || approval.Task != w.Task {
		return "", nil
	}
	task, found, err := d.Store.GetExecution(store.Queue, approval.Task)
	if err != nil {
		return "", err
	}
	if !found || task.Cancel || task.Space != w.Space || task.Worker != w.Worker {
		return "", nil
	}
	var item model.Event
	if err := d.Store.Transaction(func(tx *store.Tx) error {
		_, err := tx.Get(store.Inbox, task.Work, &item)
		return err
	}); err != nil {
		return "", err
	}
	data, err := json.Marshal(object{
		"inbox_item_id": w.ID, "approval": approval, "task_instruction": item.TaskData.Text,
	})
	if err != nil {
		return "", err
	}
	return prompt.Instruction("router.review") + "\n" + string(data), nil
}
