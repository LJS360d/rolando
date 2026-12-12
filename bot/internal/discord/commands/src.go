package commands

import (
	"rolando/internal/config"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
)

// implementation of /src command
func (h *SlashCommandsHandler) srcCommand(s *bot.Client, i *events.ApplicationCommandInteractionCreate) error {
	return h.Client.Rest.CreateInteractionResponse(i.ID(), i.Token(), discord.InteractionResponse{
		Type: discord.InteractionResponseTypeCreateMessage,
		Data: discord.MessageCreate{
			Content: config.RepoURL,
		},
	})
}
