package commands

import (
	"context"
	"fmt"
	"strconv"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
)

// implementation of /vc joinrate command
func (h *SlashCommandsHandler) vcJoinRateCommand(s *bot.Client, i *events.ApplicationCommandInteractionCreate) error {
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
				Content: "The VC join rate cannot be negative.",
				Flags:   discord.MessageFlagEphemeral,
			},
		})
	}
	if rate != nil {
		if !h.checkAdmin(i, "You are not authorized to change the VC join rate.") {
			return nil
		}
		if _, err := h.ChainsService.UpdateChainMeta(ctx, chainDoc.ID, map[string]interface{}{"vc_join_rate": *rate}); err != nil {
			s.Rest.CreateInteractionResponse(i.ID(), i.Token(), discord.InteractionResponse{
				Type: discord.InteractionResponseTypeCreateMessage,
				Data: discord.MessageCreate{
					Content: "Failed to update VC join rate.",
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
				Content: "Set VC join rate to `" + strconv.Itoa(*rate) + "` (" + strconv.FormatFloat(ratePercent, 'f', 2, 64) + "%)",
			},
		})
	}

	if chainDoc.VcJoinRate == 0 {
		ratePercent = 0
	} else {
		ratePercent = float64(1 / float64(chainDoc.VcJoinRate) * 100)
	}
	return s.Rest.CreateInteractionResponse(i.ID(), i.Token(), discord.InteractionResponse{
		Type: discord.InteractionResponseTypeCreateMessage,
		Data: discord.MessageCreate{
			Content: "Current VC join rate is `" + strconv.Itoa(chainDoc.VcJoinRate) + "` (" + strconv.FormatFloat(ratePercent, 'f', 2, 64) + "%)",
		},
	})
}
