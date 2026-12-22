package httpapi

import (
	"agentflow/internal/botinteraction"
	"agentflow/internal/domain"
	"context"
	"strings"
)

// handleDiscordTask handles Discord "/task …" through the shared IM /task
// core (im_task.go); progress goes to a public thread of the channel.
func (h *assistantHandlers) handleDiscordTask(ctx context.Context, bot domain.NotificationBot, conv domain.BotConversation, item domain.BotInteraction, user domain.User) (string, bool) {
	return h.handleIMTask(ctx, bot, conv, item, user, imTaskChannel{
		Name: "Discord",
		OpenThread: func(ctx context.Context, bot domain.NotificationBot, channelID, threadKey, _ string) string {
			return h.discordOpenTaskThread(ctx, bot, channelID, threadKey)
		},
		Format: FormatDiscordTaskProgress,
	})
}

// discordOpenTaskThread creates a public progress thread after bind. Empty on
// any failure so /task still replies ephemerally in-channel.
func (h *assistantHandlers) discordOpenTaskThread(ctx context.Context, bot domain.NotificationBot, channelID, interactionID string) string {
	if h == nil || h.repo == nil || strings.TrimSpace(channelID) == "" {
		return ""
	}
	secret, err := h.repo.BotCredential(bot.ID)
	if err != nil || strings.TrimSpace(secret) == "" {
		return ""
	}
	threadID, err := botinteraction.StartDiscordTaskThread(ctx, "", secret, channelID, interactionID)
	if err != nil || threadID == "" {
		return ""
	}
	return threadID
}

// FormatDiscordTaskProgress builds a Discord-safe progress reply (≤2000 runes).
func FormatDiscordTaskProgress(steps []string, runURL, prURL, errMsg string) string {
	return formatIMTaskProgress(steps, runURL, prURL, errMsg, func(s string) []string {
		return botinteraction.ChunkDiscordMessage(s, botinteraction.DiscordMaxTextLength)
	})
}
