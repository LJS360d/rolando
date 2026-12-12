package messages

import (
	"context"
	"errors"
	"math/rand"
	"rolando/internal/data"
	"rolando/internal/discord/helpers"
	"rolando/internal/logger"
	"rolando/internal/metrics"
	"rolando/internal/utils"
	"slices"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// OnMessageCreate handles new message events.
func (h *MessageHandler) OnMessageCreate(e *events.MessageCreate) {
	if e.GuildID == nil {
		return // Skip DMs
	}
	start := time.Now()

	m := e.Message
	if m.Author.Bot {
		return // do not process bot messages
	}
	guild, ok := h.Client.Caches.Guild(*m.GuildID)

	// Skip processing if no guild (should never happen)
	if !ok {
		return
	}

	channel, ok := h.Client.Caches.Channel(m.ChannelID)
	// Consolidate access check
	if !ok || !helpers.HasGuildTextChannelAccess(h.Client, h.Client.ID(), channel) {
		return
	}
	metrics.Inc(metrics.MsgRecv)
	metrics.GuildInc(guild.ID.String(), metrics.GuildRecv)

	// 3. Concurrent Chain State Update (Non-Blocking)
	// Update chain state for content and attachments concurrently with other operations.
	go func() {
		// Only fetch/create chainConf_ and chain once here, as they are used for all subsequent calls.
		chainConf, err := h.ChainsService.GetChainConf(context.Background(), guild.ID.String())
		if err != nil {
			logger.Errorf("Failed to fetch chain in '%s': %v", guild.Name, err)
			return
		}

		messages := make([]string, 0)
		if len(m.Content) > 3 {
			messages = append(messages, m.Content)
		}
		for _, attachment := range m.Attachments {
			if attachment.URL == "" {
				// should never happen
				continue
			}
			messages = append(messages, attachment.URL)
		}

		if len(messages) > 0 {
			if err := h.ChainsService.StoreMessages(guild.ID.String(), messages, func() {
				metrics.Since(metrics.LatStored, start)
				metrics.Add(metrics.MsgStored, int64(len(messages)))
			}); err != nil {
				logger.Errorf("Failed to update chain state in '%s': %v", guild.Name, err)
			}
		}

		// Must use the fetched chain/chainDoc from *this* goroutine
		botMember, _ := h.Client.Caches.Member(guild.ID, h.Client.ID())
		if helpers.MentionsUser(m, botMember) {
			if err := h.Client.Rest.SendTyping(m.ChannelID); err != nil {
				logger.Errorf("Failed to send typing in '%s': %v", guild.Name, err)
			}
			h.handleReply(m, chainConf.ID)
		} else if utils.RatedChoice(chainConf.ReplyRate) {
			if err := h.Client.Rest.SendTyping(m.ChannelID); err != nil {
				logger.Errorf("Failed to send typing in '%s': %v", guild.Name, err)
			}
			h.handleRandomMessage(m, guild.Name, chainConf.ID)
		}
		if utils.RatedChoice(chainConf.ReactionRate) && helpers.HasGuildAddReactionsPermissions(h.Client, h.Client.ID(), channel) {
			h.handleReaction(m)
		}
	}()
}

// handleReply sends a message in reply to a mention.
func (h *MessageHandler) handleReply(m discord.Message, chainId string) {
	message, err := h.generate(chainId)
	if err != nil {
		logger.Errorf("Failed to generate text for mention reply in '%s': %v", m.GuildID, err)
		return
	}
	if len(message) == 0 {
		return
	}

	sendData := discord.MessageCreate{
		Content: message,
		MessageReference: &discord.MessageReference{
			MessageID: new(m.ID),
			ChannelID: new(m.ChannelID),
			GuildID:   m.GuildID,
		},
	}
	h.sendMessageCreate(m.ChannelID, guildIDStr(m), sendData, "Failed to send mention reply in '%s': %v")
}

// handleRandomMessage sends a non-reply/quiet-reply message.
func (h *MessageHandler) handleRandomMessage(m discord.Message, guildName string, chainId string) {
	message, err := h.generate(chainId)
	if err != nil {
		logger.Errorf("Failed to generate text for random message in '%s': %v", guildName, err)
		return
	}
	if message == "" {
		return
	}
	if utils.RatedChoice(10) /* 10% */ {
		// the message replies to the original message without pinging the user
		sendData := discord.MessageCreate{
			Content: message,
			MessageReference: &discord.MessageReference{
				MessageID: new(m.ID),
				ChannelID: new(m.ChannelID),
				GuildID:   m.GuildID,
			},
			AllowedMentions: &discord.AllowedMentions{
				Parse: []discord.AllowedMentionType{
					discord.AllowedMentionTypeUsers,
					discord.AllowedMentionTypeRoles,
					discord.AllowedMentionTypeEveryone,
				},
				RepliedUser: false,
			},
		}
		h.sendMessageCreate(m.ChannelID, guildIDStr(m), sendData, "Failed to send random reply in '%s': %v")
		return
	}
	_, err = h.Client.Rest.CreateMessage(m.ChannelID, discord.MessageCreate{Content: message})
	replySent(guildIDStr(m), err)
	if err != nil {
		logger.Errorf("Failed to send random message in '%s': %v", guildName, err)
	}
}

// handleReaction adds a random reaction to a message.
func (h *MessageHandler) handleReaction(m discord.Message) {
	var botRoles []snowflake.ID
	if self, ok := h.Client.Caches.Member(*m.GuildID, h.Client.ID()); ok {
		botRoles = self.RoleIDs
	}

	var custom []string
	for emoji := range h.Client.Caches.Emojis(*m.GuildID) {
		if !emoji.Available {
			continue
		}
		// role-locked emojis are usable only with one of their roles
		if len(emoji.Roles) > 0 && !slices.ContainsFunc(emoji.Roles, func(r snowflake.ID) bool { return slices.Contains(botRoles, r) }) {
			continue
		}
		custom = append(custom, emoji.Reaction())
	}

	var randEmoji string
	if i := rand.Intn(len(data.EmojiUnicodes) + len(custom)); i < len(data.EmojiUnicodes) {
		randEmoji = data.EmojiUnicodes[i]
	} else {
		randEmoji = custom[i-len(data.EmojiUnicodes)]
	}
	if err := h.Client.Rest.AddReaction(m.ChannelID, m.ID, randEmoji); err != nil {
		metrics.Inc(metrics.ReactionError)
		logger.Errorf("Failed to add reaction: %v", err)
	} else {
		metrics.Inc(metrics.ReactionSent)
	}
}

// --------------------- Helpers ---------------------------

// generate is getMessage counting its outcome and generation time; the
// caller counts the send.
func (h *MessageHandler) generate(chainId string) (string, error) {
	start := time.Now()
	message, err := h.getMessage(chainId)
	metrics.Since(metrics.LatGen, start)
	switch {
	case err != nil:
		metrics.Inc(metrics.ReplyGenError)
	case message == "":
		metrics.Inc(metrics.ReplyEmpty)
	}
	return message, err
}

func replySent(guildID string, err error) {
	if err != nil {
		metrics.Inc(metrics.ReplySendError)
		return
	}
	metrics.Inc(metrics.ReplySent)
	metrics.GuildInc(guildID, metrics.GuildReplies)
}

func guildIDStr(m discord.Message) string {
	if m.GuildID == nil {
		return ""
	}
	return m.GuildID.String()
}

func (h *MessageHandler) sendMessageCreate(channelID snowflake.ID, guildLabel string, msg discord.MessageCreate, errTemplate string) {
	_, err := h.Client.Rest.CreateMessage(channelID, msg)
	if err != nil {
		var re *rest.Error
		if errors.As(err, &re) && re.Code == rest.JSONErrorCodeInvalidFormBody && msg.MessageReference != nil {
			plain := discord.MessageCreate{Content: msg.Content}
			_, err = h.Client.Rest.CreateMessage(channelID, plain)
		}
	}
	replySent(guildLabel, err)
	if err != nil {
		logger.Errorf(errTemplate, guildLabel, err)
	}
}

// Generate a message based on chain probabilities
func (h *MessageHandler) getMessage(chainId string) (string, error) {
	// Generate a random number between 4 and 25 (inclusive).
	random := utils.GetRandom(4, 25)

	switch {
	// (21/22 or approx. 95.5%) to just talk.
	case random <= 21:
		{
			msg, err := h.ChainsService.Generate(context.Background(), chainId, random)
			if err != nil {
				return "", err
			}
			return msg, nil
		}

	// (2/22 or approx. 9.1%) for a GIF
	case random <= 23:
		return h.tryGetMediaOrTalk(chainId, "gif", random)

	// (1/22 or approx. 4.5%) for an Image
	case random <= 24:
		return h.tryGetMediaOrTalk(chainId, "image", random)

	// (1/22 or approx. 4.5%) for a Video
	default:
		return h.tryGetMediaOrTalk(chainId, "video", random)
	}
}

// tryGetMediaOrTalk attempts to retrieve a specific type of media;
// if unavailable, it falls back to generating a text message.
func (h *MessageHandler) tryGetMediaOrTalk(chainId string, mediaType string, random int) (string, error) {
	ctx := context.Background()
	media, err := h.ChainsService.GetRandomMedia(ctx, chainId, mediaType)
	if err != nil {
		return "", err
	}
	if media != "" {
		return media, nil
	}

	// Fallback to text generation if media is not available.
	msg, err := h.ChainsService.Generate(ctx, chainId, random)
	if err != nil {
		return "", err
	}
	return msg, nil
}
