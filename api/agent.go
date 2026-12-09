// SPDX-License-Identifier: BUSL-1.1

package api

import (
	"context"

	"github.com/Koten-ai-org/zeus_client_golang/application"
	"github.com/Koten-ai-org/zeus_client_golang/config"
	"github.com/Koten-ai-org/zeus_client_golang/domain"
	"github.com/Koten-ai-org/zeus_client_golang/domain/journal"
	"github.com/Koten-ai-org/zeus_client_golang/observability"
	"github.com/Koten-ai-org/zeus_client_golang/ports"
)

const agentAPIComponent = "api.agent"

// AgentOptions constructs AgentAPI (Python AgentAPI.__init__).
type AgentOptions struct {
	LLM      ports.LlmPort
	Zeus     ports.ZeusPort
	Journal  journal.ExecutionJournal
	IDs      ports.IDFactory
	Config   config.RuntimeConfig
	Version  string
	Clock    ports.Clock
	Catalog  ports.CatalogStore
	Log      func(level, msg string, attrs map[string]any)
	Metrics  observability.MetricsPort
	Observer *application.Observer
}

// AgentAPI is the Mode 1 agent-plane facade (Python AgentAPI).
// The handle holds the Client without importing the root package.
type AgentAPI struct {
	host       any
	opts       AgentOptions
	middleware *application.MiddlewareChain
	cat        *CatalogAPI
}

// NewAgentAPI binds a Client (or test fake) as the facade host.
func NewAgentAPI(host any) *AgentAPI {
	if host == nil {
		return nil
	}
	return &AgentAPI{host: host, middleware: application.DefaultMiddlewareChain()}
}

// NewAgentAPIWith binds host plus ports/config (Client.Agent).
func NewAgentAPIWith(host any, opts AgentOptions) *AgentAPI {
	return &AgentAPI{host: host, opts: opts, middleware: application.DefaultMiddlewareChain()}
}

// Host is the bound Client. Nil-safe.
func (a *AgentAPI) Host() any {
	if a == nil {
		return nil
	}
	return a.host
}

// Middleware is the turn hook chain (default includes SecurityHooks).
func (a *AgentAPI) Middleware() *application.MiddlewareChain {
	if a == nil {
		return nil
	}
	return a.middleware
}

func (a *AgentAPI) catalogHandle() *CatalogAPI {
	if a == nil {
		return NewCatalogAPI(CatalogOptions{})
	}
	if a.cat == nil {
		a.cat = NewCatalogAPI(CatalogOptions{Store: a.opts.Catalog, Config: a.opts.Config})
	}
	return a.cat
}

// RunTurnParams is AgentAPI.RunTurn kwargs (Python AgentAPI.run_turn).
type RunTurnParams struct {
	Target         *config.DataTarget
	Settings       *config.ClientSettings
	Session        *domain.SessionHandle
	PriorMessages  []map[string]any
	SystemPrompt   string
	Tools          []map[string]any
	ChatRequest    map[string]any
	ChatID         string
	Model          string
	EnableSessions *bool
	BaseID         string
	LLM            ports.LlmPort
	Zeus           ports.ZeusPort
	Rewind         *bool
	InsightOutput  map[string]any
}

// RunTurn is agent.run — one sequential Mode 1 turn.
func (a *AgentAPI) RunTurn(ctx context.Context, message string, params RunTurnParams) (application.TurnResult, error) {
	if a == nil {
		return application.TurnResult{}, domain.New(domain.CodeNotImplemented, agentAPIComponent,
			domain.WithMessage("Agent API is nil"))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		if de := domain.FromContext(err); de != nil {
			return application.TurnResult{}, de
		}
		return application.TurnResult{}, err
	}
	llm := params.LLM
	if llm == nil {
		llm = a.opts.LLM
	}
	if llm == nil {
		return application.TurnResult{}, domain.New(domain.CodeNotImplemented, agentAPIComponent,
			domain.WithMessage("LLM port not wired on runtime"))
	}
	zeus := params.Zeus
	if zeus == nil {
		zeus = a.opts.Zeus
	}
	cs := a.opts.Config.Settings
	if params.Settings != nil {
		cs = config.OverlaySettings(cs, *params.Settings)
	}
	tgt := a.opts.Config.Target
	if params.Target != nil {
		tgt = *params.Target
	}
	cr := params.ChatRequest
	var extra []string
	var pack map[string]any
	if cr == nil {
		loaded, err := a.catalogHandle().LoadForTurn(ctx, LoadParams{Mode: cs.Mode, Target: &tgt, BaseID: params.BaseID})
		if err == nil {
			cr = loaded.Body
			pack = loaded.ResponseOutputSchema
			src := loaded.Source
			if src == "" {
				src = "catalog"
			}
			extra = append(extra, "chat_request: "+src)
		}
	} else if domain.ExtractScopeBrief(cr) == "" {
		merged := a.catalogHandle().EnsureScopeBrief(ctx, cr, cs.Mode, tgt)
		cr = merged.Body
		if merged.Note != "" {
			extra = append(extra, merged.Note)
		}
		if merged.ReqID != "" {
			extra = append(extra, "scope_brief.req_id="+merged.ReqID)
		}
	}
	sessionsOn := cs.DurableSessions
	if params.EnableSessions != nil {
		sessionsOn = *params.EnableSessions
	}
	sys := params.SystemPrompt
	if sys == "" {
		sys = "You are a helpful Zeus data assistant."
	}
	model := params.Model
	if model == "" {
		model = a.opts.Config.LLM.Model
	}
	dbg := a.opts.Config.Debug
	if params.Rewind != nil {
		dbg.Rewind = *params.Rewind
	}
	req := application.TurnRequest{
		Message:        message,
		Target:         tgt,
		Settings:       cs,
		Session:        params.Session,
		PriorMessages:  params.PriorMessages,
		SystemPrompt:   sys,
		Tools:          params.Tools,
		ChatRequest:    cr,
		BaseID:         params.BaseID,
		PackSchema:     pack,
		ChatID:         params.ChatID,
		Model:          model,
		EnableSessions: sessionsOn,
		InsightOutput:  params.InsightOutput,
	}
	result := application.RunAgentTurn(ctx, req, application.RunAgentTurnOpts{
		LLM:              llm,
		Zeus:             zeus,
		Journal:          a.opts.Journal,
		Middleware:       a.middleware,
		DefaultSettings:  a.opts.Config.Settings,
		DebugPolicy:      dbg,
		ZeusURL:          a.opts.Config.Zeus.URL,
		ClientFloor:      a.opts.Config.ClientFloor,
		ExtraNotes:       extra,
		IDs:              a.opts.IDs,
		ClientIP:         a.opts.Config.Client.IPAddress,
		Version:          a.opts.Version,
		StampUser:        a.opts.Config.User,
		Log:              a.opts.Log,
		ContextWindow:    a.opts.Config.LLM.ContextWindowTokens,
		ContextSoftLimit: a.opts.Config.LLM.ContextSoftLimit,
		ChatRequestsDir:  a.opts.Config.ChatRequestsDir,
		BundledDir:       a.catalogHandle().BundledDir(),
		Observer:         a.opts.Observer,
	})
	if m := a.opts.Metrics; m != nil {
		mode := cs.Mode
		if mode == "" {
			mode = "analytics"
		}
		m.Incr("zeus_client_turns_total", map[string]string{
			"status": string(result.Status),
			"mode":   mode,
		}, 1)
		if result.Err != nil {
			code := string(result.Err.Code)
			if code == "" {
				code = "agent_error"
			}
			m.Incr("zeus_client_errors_total", map[string]string{"code": code}, 1)
		}
	}
	return result, nil
}
