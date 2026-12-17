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
	cooperative bool
}

// Task and cancel go through their own handlers before reminder delivery.
var inboxPolicies = map[inboxKind]inboxPolicy{
	"message":               {router: routerTarget, cooperative: true},
	"reply":                 {router: routerTarget, cooperative: true},
	"task":                  {cooperative: true},
	"cancel":                {cooperative: true},
	"steer":                 {},
	"worker_joined":         {},
	"worker_ready":          {router: routerOnly},
	"question":              {router: routerOnly},
	"worker_message_notice": {router: routerTarget},
	"result_available":      {router: routerOnly},
}

func reminderPolicy(kind string) inboxPolicy {
	policy, known := inboxPolicies[inboxKind(kind)]
	policy.known = known
	return policy
}
