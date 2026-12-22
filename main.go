package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/apito-io/go-apito-plugin-sdk"
)

const (
	pluginID      = "hc-webhook-plugin"
	pluginVersion = "1.1.0"
)

type app struct {
	store   *Store
	deliver *Deliverer
}

func main() {
	check := URLCheck{
		AllowHTTP:    envBool("WEBHOOK_ALLOW_HTTP"),
		AllowPrivate: envBool("WEBHOOK_ALLOW_PRIVATE"),
	}
	store, err := OpenStore(dataDir())
	if err != nil {
		log.Fatalf("[%s] cannot open the endpoint store: %v", pluginID, err)
	}
	a := &app{store: store, deliver: NewDeliverer(check)}

	plugin := sdk.Init(pluginID, pluginVersion, "")
	a.register(plugin, check)
	plugin.Serve()
}

// dataDir is the engine-provided data folder, or ./data next to the binary for local runs.
func dataDir() string {
	if d := strings.TrimSpace(os.Getenv("APITO_PLUGIN_DATA_DIR")); d != "" {
		return d
	}
	exe, err := os.Executable()
	if err != nil {
		return "data"
	}
	return filepath.Join(filepath.Dir(exe), "data")
}

func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func (a *app) register(plugin *sdk.Plugin, check URLCheck) {
	endpointSchema := sdk.ObjectSchema(map[string]interface{}{
		"id":          sdk.StringSchema("Endpoint id"),
		"url":         sdk.StringSchema("Receiver URL"),
		"description": sdk.StringSchema("Note"),
		"events":      sdk.ArraySchema(sdk.StringSchema("Event type or family")),
		"active":      sdk.BooleanSchema("Deliveries are on"),
		"secret_hint": sdk.StringSchema("Last characters of the signing secret"),
	})
	plugin.RegisterRESTAPI(sdk.GETEndpoint("/endpoints", "List this project's webhook endpoints").
		WithResponseSchema(sdk.ObjectSchema(map[string]interface{}{"endpoints": sdk.ArraySchema(endpointSchema)})).Build(),
		a.guard(capRead, a.listEndpoints))
	plugin.RegisterRESTAPI(sdk.POSTEndpoint("/endpoints", "Add an endpoint; the answer shows its signing secret once").
		WithRequestSchema(sdk.ObjectSchema(map[string]interface{}{
			"url":         sdk.StringSchema("Receiver URL (https)"),
			"description": sdk.StringSchema("Note"),
			"events":      sdk.ArraySchema(sdk.StringSchema("Event type or family; empty for every event")),
			"active":      sdk.BooleanSchema("Deliveries are on"),
		})).Build(),
		a.guard(capWrite, func(ctx context.Context, pid string, args map[string]interface{}) (interface{}, error) {
			return a.createEndpoint(pid, args, check)
		}))
	plugin.RegisterRESTAPI(sdk.POSTEndpoint("/endpoints/update", "Change an endpoint").Build(),
		a.guard(capWrite, func(ctx context.Context, pid string, args map[string]interface{}) (interface{}, error) {
			return a.updateEndpoint(pid, args, check)
		}))
	plugin.RegisterRESTAPI(sdk.POSTEndpoint("/endpoints/rotate", "Give an endpoint a new signing secret (shown once)").Build(),
		a.guard(capWrite, a.rotateEndpoint))
	plugin.RegisterRESTAPI(sdk.POSTEndpoint("/endpoints/delete", "Remove an endpoint").Build(),
		a.guard(capWrite, a.deleteEndpoint))
	plugin.RegisterRESTAPI(sdk.POSTEndpoint("/endpoints/test", "Send a test.ping event to one endpoint").Build(),
		a.guard(capWrite, a.testEndpoint))

	// Engine events (contributions.events in config.yml). "Send test event" on the plugin's
	// Events tab arrives here too, as test.ping, and goes to every active endpoint.
	plugin.OnEvent(func(ctx context.Context, evt sdk.Event) error {
		return a.deliver.Dispatch(ctx, a.store, evt)
	})
}

type projectHandler func(ctx context.Context, projectID string, args map[string]interface{}) (interface{}, error)

// Capabilities the manifest declares on the endpoint routes (config.yml); the engine
// enforces them, and guard repeats the check.
const (
	capRead  = "settings.read"
	capWrite = "settings.write"
)

var errConsoleOnly = sdk.ForbiddenError("webhook endpoints are managed by project members in the console, or with an access token that has the settings capability")

// guard keeps the settings API to console members and access tokens holding the
// capability: API keys and app users get 403.
func (a *app) guard(capability string, h projectHandler) sdk.RESTHandlerFunc {
	return func(ctx context.Context, args map[string]interface{}) (interface{}, error) {
		pid := argString(args, "context_project_id")
		if pid == "" {
			return nil, sdk.BadRequestError("open a project first")
		}
		if !sdk.CallerFromArgs(args).Allow(capability) {
			return nil, errConsoleOnly
		}
		return h(ctx, pid, args)
	}
}

func (a *app) listEndpoints(_ context.Context, pid string, _ map[string]interface{}) (interface{}, error) {
	list := a.store.List(pid)
	out := make([]interface{}, 0, len(list))
	for _, e := range list {
		out = append(out, e.Public())
	}
	return map[string]interface{}{"endpoints": out}, nil
}

func (a *app) createEndpoint(pid string, args map[string]interface{}, check URLCheck) (interface{}, error) {
	in := inputFromArgs(args)
	ep, err := a.store.Create(pid, in, check)
	if err != nil {
		return nil, sdk.BadRequestError(err.Error())
	}
	return withSecret(ep), nil
}

func (a *app) updateEndpoint(pid string, args map[string]interface{}, check URLCheck) (interface{}, error) {
	id := argString(args, "body_id")
	if id == "" {
		return nil, sdk.BadRequestError("id is required")
	}
	ep, err := a.store.Update(pid, id, inputFromArgs(args), check)
	if err != nil {
		return nil, sdk.BadRequestError(err.Error())
	}
	return ep.Public(), nil
}

func (a *app) rotateEndpoint(_ context.Context, pid string, args map[string]interface{}) (interface{}, error) {
	ep, err := a.store.Rotate(pid, argString(args, "body_id"))
	if err != nil {
		return nil, sdk.NotFoundError(err.Error())
	}
	return withSecret(ep), nil
}

func (a *app) deleteEndpoint(_ context.Context, pid string, args map[string]interface{}) (interface{}, error) {
	if err := a.store.Delete(pid, argString(args, "body_id")); err != nil {
		return nil, sdk.NotFoundError(err.Error())
	}
	return map[string]interface{}{"ok": true}, nil
}

func (a *app) testEndpoint(ctx context.Context, pid string, args map[string]interface{}) (interface{}, error) {
	ep, ok := a.store.Get(pid, argString(args, "body_id"))
	if !ok {
		return nil, sdk.NotFoundError("endpoint not found")
	}
	evt := sdk.Event{
		ID:         fmt.Sprintf("test_%d", time.Now().UnixNano()),
		Type:       "test.ping",
		Version:    1,
		OccurredAt: time.Now().UTC().Format(time.RFC3339),
		ProjectID:  pid,
		Actor:      argString(args, "context_user_id"),
		Data:       map[string]interface{}{"message": "Test event from the Apito console"},
		Attempt:    1,
	}
	status, err := a.deliver.Post(ctx, ep, evt)
	a.store.Record(pid, ep.ID, evt.ID, status, err)
	res := map[string]interface{}{"ok": err == nil, "status": status}
	if err != nil {
		res["error"] = err.Error()
	}
	return res, nil
}

func withSecret(ep Endpoint) map[string]interface{} {
	out := ep.Public()
	out["secret"] = ep.Secret
	return out
}

func inputFromArgs(args map[string]interface{}) EndpointInput {
	var in EndpointInput
	if v, ok := args["body_url"].(string); ok {
		in.URL = &v
	}
	if v, ok := args["body_description"].(string); ok {
		in.Description = &v
	}
	if v, ok := args["body_active"].(bool); ok {
		in.Active = &v
	}
	if raw, ok := args["body_events"]; ok {
		in.EventsSet = true
		in.Events = stringList(raw)
	}
	return in
}

func stringList(raw interface{}) []string {
	switch v := raw.(type) {
	case []interface{}:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return v
	case string:
		return strings.Split(v, ",")
	}
	return nil
}

func argString(args map[string]interface{}, key string) string {
	if v, ok := args[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}
