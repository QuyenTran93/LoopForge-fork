package httpapi

import (
	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"context"
	"net/http"
	"strings"
)

// Run decision attribution (docs/plans/2026-12-21-slack-bot-gate-card-sync.md,
// Q3 and assumption A1). Handlers that decide a run put the decider in the
// engine context (engine.WithActor); the engine stamps it on the decision
// event and the action card sync shows it.
//
// Precedence: a scheduled automation (schedule job or assistant task, marked
// by the scheduler only) > the IM sender of a chat turn > the signed-in user,
// with the channel they used: mcp for assistant/MCP tool hops, api for bearer
// tokens, web otherwise.

// runAutomation marks a context as a scheduled automation turn. It is set
// only by the scheduler (runScheduleJobPromptResult, executeAssistantTask)
// and carried into agent tool hops; request data cannot create it.
type runAutomation struct {
	SourceType string // schedule_job or assistant_task
	SourceID   string
	Name       string
}

type runAutomationKey struct{}

// withRunAutomation marks ctx as a scheduled automation turn unless an outer
// caller (the schedule job around an assistant task) already did.
func withRunAutomation(ctx context.Context, a runAutomation) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := runAutomationFrom(ctx); ok {
		return ctx
	}
	return context.WithValue(ctx, runAutomationKey{}, a)
}

func runAutomationFrom(ctx context.Context) (runAutomation, bool) {
	if ctx == nil {
		return runAutomation{}, false
	}
	a, ok := ctx.Value(runAutomationKey{}).(runAutomation)
	return a, ok && a.SourceType != ""
}

// runActorChannelKey names the surface a user acted through when the HTTP
// request alone cannot tell (MCP tool hops through LocalInvoker).
type runActorChannelKey struct{}

func withRunActorChannel(ctx context.Context, channel string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, runActorChannelKey{}, channel)
}

// requestRunActor is the decider of a run operation requested by r.
func (d deps) requestRunActor(r *http.Request) domain.RunActor {
	ctx := r.Context()
	if a, ok := runAutomationFrom(ctx); ok {
		return domain.RunActor{Kind: domain.RunActorAutomation, SourceType: a.SourceType, SourceID: a.SourceID, Name: a.Name}
	}
	user, _ := ctx.Value(requestUserContextKey{}).(*auth.User)
	if user == nil || user.IsGuest {
		if u, ok := d.requestUser(r, true); ok {
			user = u
		}
	}
	actor := domain.RunActor{Kind: domain.RunActorUser}
	if user != nil && !user.IsGuest {
		actor.UserID = user.ID
		actor.Name = strings.TrimSpace(user.ChineseName)
		if actor.Name == "" {
			actor.Name = user.LoginName
		}
	}
	if im, ok := botChatActorFrom(ctx); ok {
		actor.Channel = im.Channel
		if im.SenderName != "" {
			actor.Name = im.SenderName
		}
		return actor
	}
	if ch, _ := ctx.Value(runActorChannelKey{}).(string); ch != "" {
		actor.Channel = ch
		return actor
	}
	if _, bearer := bearerToken(r); bearer {
		actor.Channel = "api"
	} else {
		actor.Channel = "web"
	}
	return actor
}

// runActorContext is the request context carrying its run actor.
func (d deps) runActorContext(r *http.Request) context.Context {
	return engine.WithActor(r.Context(), d.requestRunActor(r))
}

// botRunActorContext is ctx carrying the bound platform user who clicked an
// IM card, named by display name and channel.
func botRunActorContext(ctx context.Context, bot domain.NotificationBot, user domain.User) context.Context {
	name := strings.TrimSpace(user.ChineseName)
	if name == "" {
		name = user.LoginName
	}
	return engine.WithActor(ctx, domain.RunActor{Kind: domain.RunActorUser, UserID: user.ID, Name: name, Channel: bot.ChannelKind()})
}
