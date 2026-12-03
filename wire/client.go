package wire

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/edoski/lease/core"
)

// ClientProtocol is the client API's major (design §5.4).
const ClientProtocol = "lease-client/1"

// lease-client/1's methods: hello, and the four the core runs.
const (
	MethodHello   = "hello"
	MethodPort    = "port"
	MethodSpawn   = "spawn"
	MethodNeed    = "need"
	MethodRelease = "release"
)

// ClientMethods is what hello lists.
var ClientMethods = []string{MethodHello, MethodPort, MethodSpawn, MethodNeed, MethodRelease}

// The request bodies, one per method (§5.4).
type (
	Hello struct {
		Protocol string `json:"protocol"`
	}
	PortReq struct {
		Name string `json:"name"`
	}
	ReleaseReq struct {
		Name string `json:"name"`
	}
	SpawnReq struct {
		Name        string            `json:"name"`
		Argv        []string          `json:"argv"`
		Cwd         string            `json:"cwd"`
		Env         map[string]string `json:"env"`
		Ready       string            `json:"ready"`
		ReadyWithin int               `json:"ready_within"`
		Stop        []string          `json:"stop"`
		StopWithin  int               `json:"stop_within"`
		StopSignal  string            `json:"stop_signal"`
	}
	NeedReq struct {
		Name   string          `json:"name"`
		Kind   string          `json:"kind"`
		Recipe string          `json:"recipe"`
		Params json.RawMessage `json:"params"`
	}
)

// Hello checks a hello's body: the client's protocol must be this one's
// major; another is contract, and a hello that names none bad params (§5.4).
func (r *Request) Hello() *core.Refusal {
	var b Hello
	if json.Unmarshal(r.Body, &b) != nil || b.Protocol == "" {
		return badBody(`hello takes {protocol: "` + ClientProtocol + `"}`)
	}
	if b.Protocol != ClientProtocol {
		return core.Refuse(core.ClassContract, "hello asks for %s; this daemon serves %s", b.Protocol, ClientProtocol)
	}
	return nil
}

// ClientMethod is an api request's method, its body decoded once: the
// method the core runs. hello is none of them (Hello). A body that does
// not decode as its method's is refused, bad params; a method this daemon
// does not serve, contract.
func (r *Request) ClientMethod() (core.ClientMethod, *core.Refusal) {
	switch r.Method {
	case MethodPort:
		var b PortReq
		if json.Unmarshal(r.Body, &b) != nil {
			return nil, badBody("port takes {name}")
		}
		return core.ClientPort{Name: b.Name}, nil
	case MethodRelease:
		var b ReleaseReq
		if json.Unmarshal(r.Body, &b) != nil {
			return nil, badBody("release takes {name}")
		}
		return core.ClientRelease{Name: b.Name}, nil
	case MethodSpawn:
		var b SpawnReq
		if json.Unmarshal(r.Body, &b) != nil {
			return nil, badBody("spawn takes {name, argv, cwd, env, ready, ready_within, stop, stop_within, stop_signal}")
		}
		return b.method()
	case MethodNeed:
		var b NeedReq
		if json.Unmarshal(r.Body, &b) != nil || b.Name == "" || (b.Kind == "") == (b.Recipe == "") {
			return nil, badBody("need takes {name, kind or recipe, params}")
		}
		return b.method()
	}
	return nil, core.Refuse(core.ClassContract, "%s has no method %s", ClientProtocol, r.Method)
}

func badBody(cause string) *core.Refusal {
	return core.Refuse(core.ClassRefused, "bad params: %s", cause)
}

func (s SpawnReq) method() (core.ClientMethod, *core.Refusal) {
	if len(s.Argv) == 0 {
		return nil, badBody("spawn needs argv")
	}
	p := core.Proc{Name: s.Name, Exe: core.AbsPath(s.Argv[0]), Cwd: core.RelPath(s.Cwd),
		ReadyWithin: core.Seconds(max(s.ReadyWithin, 0)), StopSignal: core.Signal(s.StopSignal)}
	for _, a := range s.Argv {
		p.Argv = append(p.Argv, core.Text(a))
	}
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		p.Env = append(p.Env, core.EnvVar{Key: k, Value: core.Text(s.Env[k])})
	}
	for _, a := range s.Stop {
		p.Stop.Argv = append(p.Stop.Argv, core.Text(a))
	}
	p.Stop.Within = core.Seconds(max(s.StopWithin, 0))
	pr, err := core.ParseProbe(s.Ready)
	if err != nil {
		return nil, badBody(err.Error())
	}
	p.Ready = pr
	return core.ClientSpawn{Proc: p}, nil
}

func (n NeedReq) method() (core.ClientMethod, *core.Refusal) {
	need := core.Need{Name: n.Name}
	if n.Kind != "" {
		var params map[string]any
		if len(n.Params) > 0 && json.Unmarshal(n.Params, &params) != nil {
			return nil, badBody("a kind need's params are a table")
		}
		canon, _ := json.Marshal(params) // map keys sorted: the same params give the same bytes
		need.Of = core.NeedKind{Kind: n.Kind, Params: canon}
		return core.ClientNeed{Need: need}, nil
	}
	params := map[string]string{}
	if len(n.Params) > 0 && json.Unmarshal(n.Params, &params) != nil {
		return nil, badBody("a recipe need's params are strings")
	}
	need.Of = core.NeedRecipe{Recipe: n.Recipe, Params: params}
	return core.ClientNeed{Need: need}, nil
}
