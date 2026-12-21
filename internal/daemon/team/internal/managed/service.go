package managed

import (
	"context"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
)

// Service owns managed sessions on one device. Engine passes each consumer only the
// capabilities it needs, keeping device decisions separate from execution.
type Service interface {
	GetHost() ManagedHost
	GetHooks() Hooks
	GetDeviceControl() DeviceControl

	Mode() string
	WatchAgents(ctx context.Context, changed func())
	InvalidateCredentials()
	Close()
}

// Keep the concrete method set private as well. A type assertion on a role's
// host must not recover the device control or lifecycle interfaces.
type serviceView struct{ Service }
type hostView struct{ ManagedHost }
type hooksView struct{ Hooks }
type deviceView struct{ DeviceControl }

// Config binds both roles to the same Server and local CLI endpoint.
// An empty WorkerHome selects a Router-only host.
type Config struct {
	RouterHome   string
	RouterWork   string
	WorkerHome   string
	Workspace    string
	ServerOrigin string
	AgentSocket  string
	Mock         bool
}

func New(ctx context.Context, cfg Config) Service {
	return serviceView{newHost(ctx, cfg)}
}

func (r *host) GetHost() ManagedHost            { return hostView{r} }
func (r *host) GetHooks() Hooks                 { return hooksView{r} }
func (r *host) GetDeviceControl() DeviceControl { return deviceView{r} }

// ManagedHost is the complete execution surface of the built-in host.
// A decorator may support only Host and a subset of the other capabilities.
type ManagedHost interface {
	Host
	WorkerHost
	Recovery
	RouterCLI
	WorkerCLI
	ApprovalReviewer
	TaskProof
}

// Host can be decorated without granting access to device management.
// Additional capabilities must be implemented explicitly by a decorator.
type Host interface {
	Probe() Capabilities
	StartRouter(ctx context.Context, spec model.Spec) (Evidence, error)
	Launch(ctx context.Context, spec model.Spec) (Evidence, error)
	Inspect(ctx context.Context, claim string) (Evidence, error)
	Reserve(ctx context.Context, spec model.Spec) error
	Start(ctx context.Context, spec model.Spec) (Evidence, error)
	DeferReminder(spec model.Spec) bool
	Input(ctx context.Context, spec model.Spec, text string, images ...Image) (Evidence, error)
	Steer(ctx context.Context, spec model.Spec, text string) (Evidence, error)
	Interrupt(ctx context.Context, spec model.Spec, expectedTurn string) error
	Reconcile(ctx context.Context, spec model.Spec) (Evidence, error)
	Refresh(ctx context.Context, spec model.Spec, token string) error
}

type WorkerHost interface {
	WorkerGrants
	Attachment(session string) (Evidence, string, error)
	Release(spec model.Spec) error
	WithinWorkspace(path string) bool
}

type WorkerGrants interface {
	WorkerGrant(session string) (Evidence, string, error)
}

type TaskProof interface {
	ProofHash(spec model.Spec) (string, error)
}

type Recovery interface {
	RouterResumer
	RouterRetirer
	WorkerResumer
	InterruptedWorkerRecovery
}

type RouterResumer interface {
	ResumeRouter(ctx context.Context, spec model.Spec, thread string) (Evidence, error)
}

type RouterRetirer interface {
	RetireRouter(spec model.Spec)
}

type WorkerResumer interface {
	ResumeWorker(ctx context.Context, spec model.Spec, thread string) (Evidence, error)
}

type InterruptedWorkerRecovery interface {
	RecoverInterruptedWorker(ctx context.Context, spec model.Spec, thread, turn string) (Evidence, error)
}

// Each coordinator owns the retry window for one Agent service.
type RouterSessions interface {
	Inspect(ctx context.Context, spec model.Spec, thread string, authorize func(ctx context.Context) (string, error)) (Evidence, error)
	Retire(spec model.Spec)
}

func NewRouterSessions(host Host) RouterSessions {
	return &routerSessions{Host: host}
}

// CLI calls are authorized against a live turn. Neither role can decide
// a device approval on behalf of its owner.
type RouterCLI interface {
	RouterShellBinding(key string) (Evidence, bool)
}

type WorkerCLI interface {
	WorkerShellBinding(key string) (Evidence, string, bool)
	QueueWorkerReport(key string, expected Evidence, summary string) error
}

type ApprovalReviewer interface {
	WorkerApprovalForReview(space, id string) (CommandApproval, bool)
}

type DeviceControl interface {
	Profiles() Profiles
	RouterApprovalStatus(space string) ApprovalStatus
	DecideCommand(space, id, action string, ownerVerified bool) (string, error)
}

type Profiles interface {
	Refresh(changed func())
	Settings(space string) (map[string]any, error)
	Update(raw []byte, revision string, changed func()) error
	LoginStatus() (string, bool)
	LoginMissing(changed func())
}

// Hooks are installed before execution starts.
type Hooks interface {
	ConfigureIdle(wake func())
	ConfigureRouterReplies(recorder RouterReplyRecorder)
	ConfigureRouterLoss(notify func(space, claim string))
	WorkerHooks
}

type WorkerHooks interface {
	ConfigureFacts(facts Facts)
	ConfigureWorkerApproval(request WorkerApprovalRequest)
	ConfigureWorkerLoss(notify func(space, claim, task string))
}

type RouterReplyRecorder interface {
	CanAcceptReply(active int) bool
	RecordReply(reply RouterReply)
}

type Facts interface {
	Save(proof Evidence) error
	Load(claim string) (Evidence, error)
}

// Execution evidence is shared by the host, credential renewals and durable storage.
type Evidence = model.Evidence
type RouterReply = model.RouterReply
type Image = runtime.Image
type Capabilities = runtime.Capabilities

var (
	ErrBinding     = runtime.ErrBinding
	ErrUnavailable = runtime.ErrUnavailable
	ErrBusy        = runtime.ErrBusy
)
