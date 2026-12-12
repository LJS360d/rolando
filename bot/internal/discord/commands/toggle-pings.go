package commands

import (
	"context"
	"fmt"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
)

// implementation of /togglepings command
func (h *SlashCommandsHandler) togglePingsCommand(s *bot.Client, i *events.ApplicationCommandInteractionCreate) error {
	guildID := i.GuildID().String()
	chain, err := h.ChainsService.GetChainConf(context.Background(), guildID)
	if err != nil {
		s.Rest.CreateInteractionResponse(i.ID(), i.Token(), discord.InteractionResponse{
			Type: discord.InteractionResponseTypeCreateMessage,
			Data: discord.MessageCreate{
				Content: "Failed to retrieve chain data.",
				Flags:   discord.MessageFlagEphemeral,
			},
		})
		return fmt.Errorf("get chain config: %w", err)
	}

	if _, err := h.ChainsService.UpdateChainMeta(context.Background(), guildID, map[string]interface{}{"pings": !chain.Pings}); err != nil {
		s.Rest.CreateInteractionResponse(i.ID(), i.Token(), discord.InteractionResponse{
			Type: discord.InteractionResponseTypeCreateMessage,
			Data: discord.MessageCreate{
				Content: "Failed to toggle pings state.",
				Flags:   discord.MessageFlagEphemeral,
			},
		})
		return fmt.Errorf("update chain meta: %w", err)
	}

	state := "disabled"
	if !chain.Pings {
		state = "enabled"
	}
	return s.Rest.CreateInteractionResponse(i.ID(), i.Token(), discord.InteractionResponse{
		Type: discord.InteractionResponseTypeCreateMessage,
		Data: discord.MessageCreate{
			Content: "Pings are now `" + state + "`",
		},
	})
}
