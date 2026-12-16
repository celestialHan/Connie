package daemon

type inboxKind string

type routerRoute uint8

const (
	noRouterInbox routerRoute = iota
	routerOnly
	routerTarget
)

type inboxPolicy struct {
	known       bool
	router      routerRoute
	routerHint  func(w work) string
	assignment  bool
	cooperative bool
}

// Task and cancel go through their own handlers before reminder delivery.
// Only Workers receive task assignments. Unknown kinds never grant authority.
var inboxPolicies = map[inboxKind]inboxPolicy{
	"message":       {router: routerTarget, routerHint: routerMessageHint, assignment: true, cooperative: true},
	"reply":         {router: routerTarget, assignment: true, cooperative: true},
	"task":          {assignment: true, cooperative: true},
	"cancel":        {cooperative: true},
	"steer":         {},
	"worker_joined": {},
	"worker_ready":  {router: routerOnly},
	"question": {router: routerOnly, routerHint: func(w work) string {
		return " Answer the Worker with connie send --space " + w.Space +
			" --target " + w.Worker + " --reply-to " + w.ID +
			" --text \"<answer>\" --json."
	}},
	"worker_message_notice": {router: routerTarget, routerHint: func(w work) string {
		return " The user already sent this message directly to the Worker. This is for your awareness only. Do not forward it or reply to it."
	}},
	"result_available": {router: routerOnly, routerHint: func(w work) string {
		return " Inspect the task and its result in the space log."
	}},
}

func reminderPolicy(kind string) inboxPolicy {
	policy, known := inboxPolicies[inboxKind(kind)]
	policy.known = known
	return policy
}
