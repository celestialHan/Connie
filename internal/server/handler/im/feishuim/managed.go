package feishuim

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"connie/internal/infra/privatefs"
	"connie/internal/server/model"
	imservice "connie/internal/server/service/im"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

const providerID = "feishu"

type Provider struct {
	profiles       []BotProfile
	path, lockPath string
	logger         *slog.Logger
}

func NewProvider(configDir, path, lockPath string, logger *slog.Logger) *Provider {
	p := &Provider{path: path, lockPath: lockPath, logger: logger}
	if configDir != "" {
		config, err := filepath.Abs(filepath.Join(configDir, "feishu-bots.json"))
		if err == nil {
			p.profiles, err = loadBotProfiles(config)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			emit(logger, slog.LevelWarn, "im.start_failed", "reason", "config_read")
		}
	}
	return p
}

func (*Provider) Channel() model.IMChannel {
	return model.IMChannel{ID: providerID, Name: "飞书", ChatHint: "oc_…", SenderHint: "每行一个成员 open_id，可写成 ou_…=显示名。", Reactions: true}
}

func (p *Provider) Bots() []model.IMBot {
	bots := make([]model.IMBot, 0, len(p.profiles))
	for _, profile := range p.profiles {
		bots = append(bots, model.IMBot{ID: profile.AppID, Name: profile.Name, Owner: profile.Owner})
	}
	return bots
}

func (p *Provider) ValidateBinding(b model.IMBinding) error {
	for _, profile := range p.profiles {
		if profile.AppID == b.BotID {
			return profile.config(b).validate()
		}
	}
	return errors.New("unknown Feishu bot")
}

// BotProfile is read from a Server-owned private registry.
type BotProfile struct {
	AppID     string `json:"app_id"`
	TenantKey string `json:"tenant_key"`
	BotOpenID string `json:"bot_open_id"`
	Name      string `json:"name"`
	Owner     string `json:"owner_id,omitempty"`
	AppSecret string `json:"app_secret"`
}

func loadBotProfiles(path string) ([]BotProfile, error) {
	var profiles []BotProfile
	if err := privatefs.ReadJSON(path, &profiles); err != nil {
		return nil, err
	}
	if len(profiles) > 64 {
		return nil, errors.New("too many Feishu bot profiles")
	}
	seen := make(map[string]bool, len(profiles))
	for i := range profiles {
		b := &profiles[i]
		if b.Owner == "" {
			b.Owner = "local-user"
		}
		b.AppSecret = strings.TrimSpace(b.AppSecret)
		b.Name = shorten(b.Name, 160)
		if !validID(b.AppID, "cli_") || !identifier.MatchString(b.TenantKey) || !validID(b.BotOpenID, "ou_") ||
			b.Name == "" || !identifier.MatchString(b.Owner) || b.AppSecret == "" || len(b.AppSecret) > 1024 || seen[b.AppID] {
			return nil, errors.New("invalid Feishu bot profile")
		}
		seen[b.AppID] = true
	}
	return profiles, nil
}

func (p BotProfile) config(b model.IMBinding) Config {
	return Config{AppID: p.AppID, TenantKey: p.TenantKey, BotOpenID: p.BotOpenID, SpaceID: b.SpaceID,
		ChatID: b.ChatID, ChatName: b.ChatName, AllowedSenders: b.AllowedSenders, DisableReactions: b.DisableReactions}
}

type managedConnie struct {
	source  model.IMSource
	binding model.IMBinding
}

func (c managedConnie) submit(ctx context.Context, request json.RawMessage) (string, error) {
	return c.source.SubmitIMMessage(ctx, c.binding, request)
}

func (c managedConnie) log(ctx context.Context, after int64) ([]logEntry, error) {
	return c.source.IMReplyLog(ctx, c.binding, after, logPageSize)
}

type botRun struct {
	client *feishuClient
	stop   func()
}

type projectRun struct {
	bridge   *bridge
	revision string
	stop     func()
}

type managedRoute struct{ bot, chat string }

type manager struct {
	source   model.IMSource
	store    imservice.Journal
	logger   *slog.Logger
	profiles map[string]BotProfile
	bots     map[string]botRun
	projects map[string]projectRun
	mu       sync.RWMutex
	routes   map[managedRoute]*bridge
	connect  func(profile BotProfile, receive receiveMessage) (*feishuClient, func(ctx context.Context) error)
}

// Run serves all registered Feishu project bindings for this Server. It shares
// a connection per bot and retries unavailable storage or connections in place.
func (p *Provider) Run(ctx context.Context, source model.IMSource) {
	if len(p.profiles) == 0 {
		return
	}
	path, pathErr := filepath.Abs(p.path)
	lockPath, lockErr := filepath.Abs(p.lockPath)
	if pathErr != nil || lockErr != nil {
		emit(p.logger, slog.LevelWarn, "im.start_failed", "reason", "journal_unavailable")
		return
	}
	for ctx.Err() == nil {
		if runManaged(ctx, source, p.profiles, path, lockPath, p.logger) {
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(backgroundRetry):
		}
	}
}

func runManaged(ctx context.Context, source model.IMSource, profiles []BotProfile, path, lockPath string, logger *slog.Logger) bool {
	if err := privatefs.CheckDirectory(filepath.Dir(lockPath)); err != nil {
		emit(logger, slog.LevelWarn, "im.start_failed", "reason", "journal_unavailable")
		return false
	}
	lock, err := privatefs.Lock(lockPath, false)
	if err != nil {
		emit(logger, slog.LevelWarn, "im.start_failed", "reason", "lock_unavailable")
		return false
	}
	defer lock.Close()
	store, err := imservice.OpenJournal(path, "")
	if err != nil {
		emit(logger, slog.LevelWarn, "im.start_failed", "reason", "journal_unavailable")
		return false
	}
	defer store.Close()
	m := manager{source: source, store: store, logger: logger, profiles: make(map[string]BotProfile),
		bots: make(map[string]botRun), projects: make(map[string]projectRun)}
	for _, profile := range profiles {
		m.profiles[profile.AppID] = profile
	}
	m.connect = func(profile BotProfile, receive receiveMessage) (*feishuClient, func(ctx context.Context) error) {
		client, ws := newFeishuClient(Config{AppID: profile.AppID}, profile.AppSecret, logger, receive)
		return client, ws.Start
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		bindings, err := source.IMBindings(ctx, providerID)
		if err == nil {
			m.reconcile(ctx, bindings)
		} else if ctx.Err() == nil {
			emit(logger, slog.LevelWarn, "im.work_retry", "stage", "read_bindings", "reason", "unavailable", "result", "retry")
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	m.reconcile(ctx, nil)
	return true
}

func (m *manager) reconcile(ctx context.Context, bindings []model.IMBinding) {
	desired := make(map[string]model.IMBinding, len(bindings))
	for _, binding := range bindings {
		if _, configured := m.profiles[binding.BotID]; configured {
			desired[binding.SpaceID] = binding
		}
	}
	for space, current := range m.projects {
		if desired[space].Revision != current.revision {
			current.stop()
			delete(m.projects, space)
		}
	}
	routes := make(map[managedRoute]*bridge, len(desired))
	used := make(map[string]bool)
	starting := make(map[string]func(ctx context.Context) error)
	for space, binding := range desired {
		profile := m.profiles[binding.BotID]
		bot, ok := m.bots[binding.BotID]
		if !ok {
			client, connect := m.connect(profile, func(ctx context.Context, event *larkim.P2MessageReceiveV1) error {
				return m.receive(ctx, profile.AppID, event)
			})
			bot.client = client
			m.bots[binding.BotID], starting[binding.BotID] = bot, connect
		}
		used[binding.BotID] = true
		project, ok := m.projects[space]
		if !ok {
			cfg := profile.config(binding)
			b := &bridge{config: cfg, journal: m.store.ForBinding(cfg.bindingKey()),
				feishu: &feishuClient{sdk: bot.client.sdk, users: make(map[string]cachedName)},
				connie: managedConnie{m.source, binding}, logger: m.logger, wake: make(chan struct{}, 1),
				active: func(ctx context.Context) (bool, error) { return m.source.IMBindingActive(ctx, binding) }}
			project = projectRun{bridge: b, revision: binding.Revision, stop: runBackground(ctx, b.run)}
			m.projects[space] = project
		}
		routes[managedRoute{binding.BotID, binding.ChatID}] = project.bridge
	}
	m.mu.Lock()
	m.routes = routes
	m.mu.Unlock()
	for id, connect := range starting {
		bot := m.bots[id]
		bot.stop = runBackground(ctx, func(ctx context.Context) {
			for ctx.Err() == nil {
				_ = connect(ctx)
				if ctx.Err() != nil {
					return
				}
				emit(m.logger, slog.LevelWarn, "im.connection_lost", "reason", "connection_lost")
				select {
				case <-ctx.Done():
				case <-time.After(backgroundRetry):
				}
			}
		})
		m.bots[id] = bot
	}
	for id, bot := range m.bots {
		if !used[id] {
			bot.stop()
			delete(m.bots, id)
		}
	}
}

func runBackground(ctx context.Context, run func(ctx context.Context)) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	return func() { cancel(); <-done }
}

func (m *manager) receive(ctx context.Context, bot string, event *larkim.P2MessageReceiveV1) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if event == nil || event.Event == nil || event.Event.Message == nil {
		return nil
	}
	m.mu.RLock()
	b := m.routes[managedRoute{bot, value(event.Event.Message.ChatId)}]
	m.mu.RUnlock()
	if b == nil {
		return nil
	}
	return b.receive(ctx, event)
}
