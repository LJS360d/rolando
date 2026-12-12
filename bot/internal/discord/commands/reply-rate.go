package commands

import (
	"context"
	"fmt"
	"strconv"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
)

// implementation of /replyrate command
func (h *SlashCommandsHandler) replyRateCommand(s *bot.Client, i *events.ApplicationCommandInteractionCreate) error {
	ctx := context.Background()
	options := i.SlashCommandInteractionData().Options
	var rate *int
	for _, option := range options {
		if option.Name == "rate" && option.Type == discord.ApplicationCommandOptionTypeInt {
			value := int(option.Int())
			rate = &value
			break
		}
	}

	chainDoc, err := h.ChainsService.GetChainConf(ctx, i.GuildID().String())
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
	var ratePercent float64
	if rate != nil && *rate < 0 {
		return s.Rest.CreateInteractionResponse(i.ID(), i.Token(), discord.InteractionResponse{
			Type: discord.InteractionResponseTypeCreateMessage,
			Data: discord.MessageCreate{
				Content: "The reply rate cannot be negative.",
				Flags:   discord.MessageFlagEphemeral,
			},
		})
	}
	if rate != nil {
		if !h.checkAdmin(i, "You are not authorized to change the reply rate.") {
			return nil
		}
		if _, err := h.ChainsService.UpdateChainMeta(ctx, chainDoc.ID, map[string]interface{}{"reply_rate": *rate}); err != nil {
			s.Rest.CreateInteractionResponse(i.ID(), i.Token(), discord.InteractionResponse{
				Type: discord.InteractionResponseTypeCreateMessage,
				Data: discord.MessageCreate{
					Content: "Failed to update reply rate.",
					Flags:   discord.MessageFlagEphemeral,
				},
			})
			return fmt.Errorf("update chain meta: %w", err)
		}
		if *rate == 0 {
			ratePercent = 0
		} else {
			ratePercent = float64(1 / float64(*rate) * 100)
		}
		return s.Rest.CreateInteractionResponse(i.ID(), i.Token(), discord.InteractionResponse{
			Type: discord.InteractionResponseTypeCreateMessage,
			Data: discord.MessageCreate{
				Content: "Set reply rate to `" + strconv.Itoa(*rate) + "` (" + strconv.FormatFloat(ratePercent, 'f', 2, 64) + "%)",
			},
		})
	}

	if chainDoc.ReplyRate == 0 {
		ratePercent = 0
	} else {
		ratePercent = float64(1 / float64(chainDoc.ReplyRate) * 100)
	}
	return s.Rest.CreateInteractionResponse(i.ID(), i.Token(), discord.InteractionResponse{
		Type: discord.InteractionResponseTypeCreateMessage,
		Data: discord.MessageCreate{
			Content: "Current reply rate is `" + strconv.Itoa(chainDoc.ReplyRate) + "` (" + strconv.FormatFloat(ratePercent, 'f', 2, 64) + "%)",
		},
	})
}
