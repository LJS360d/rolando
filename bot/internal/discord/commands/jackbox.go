package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
)

func (h *SlashCommandsHandler) jackboxCommand(client *bot.Client, i *events.ApplicationCommandInteractionCreate) error {
	if h.Jackbox == nil {
		return client.Rest.CreateInteractionResponse(i.ID(), i.Token(), discord.InteractionResponse{
			Type: discord.InteractionResponseTypeCreateMessage,
			Data: discord.MessageCreate{
				Content: "Jackbox integration is not configured.",
				Flags:   discord.MessageFlagEphemeral,
			},
		})
	}
	if i.GuildID() == nil {
		return client.Rest.CreateInteractionResponse(i.ID(), i.Token(), discord.InteractionResponse{
			Type: discord.InteractionResponseTypeCreateMessage,
			Data: discord.MessageCreate{
				Content: "This command is only available in a server.",
				Flags:   discord.MessageFlagEphemeral,
			},
		})
	}

	err := i.DeferCreateMessage(true)
	if err != nil {
		return err
	}

	data := i.SlashCommandInteractionData()
	code := strings.TrimSpace(data.String("code"))

	guildID := i.GuildID().String()

	if code == "" {
		h.Jackbox.Stop(guildID)
		_, err = client.Rest.UpdateInteractionResponse(client.ApplicationID, i.Token(), discord.NewMessageUpdate().WithContent("Jackbox session cleared for this server."))
		return err
	}

	ctx := context.Background()
	appTag, err := h.Jackbox.Start(ctx, guildID, code)
	if err != nil {
		client.Rest.UpdateInteractionResponse(client.ApplicationID, i.Token(), discord.NewMessageUpdate().WithContent("Could not join: "+err.Error()))
		return fmt.Errorf("jackbox start: %w", err)
	}

	room := strings.ToUpper(strings.TrimSpace(code))
	msg := "Joined Jackbox room **" + room + "** (`" + appTag + "`)."
	_, err = client.Rest.UpdateInteractionResponse(client.ApplicationID, i.Token(), discord.NewMessageUpdate().WithContent(msg))
	return err
}
