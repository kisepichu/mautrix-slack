// mautrix-slack - A Matrix-Slack puppeting bridge.
// Copyright (C) 2026 kisepichu
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package connector

import (
	"cmp"
	"context"
	"fmt"
	"html"
	"slices"
	"strings"

	"github.com/rs/zerolog"
	"github.com/slack-go/slack"
	"go.mau.fi/util/ptr"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/format"

	"go.mau.fi/mautrix-slack/pkg/slackid"
)

// activityItem is the content of an Activity item. It is rendered when the Activity portal handles the event, which
// is after the original event was handled in its channel portal, so the original is in the database and can be
// linked.
type activityItem struct {
	// Portal is the channel portal of the original message.
	Portal    *bridgev2.Portal
	ChannelID string
	// Message is the original message. For reaction items it only has the ts of the reacted message; the text is
	// fetched from Slack when the item is rendered.
	Message *slack.Msg
	Match   activityMatch
	// Reaction is the emoji name, for reaction items.
	Reaction string
}

func (s *SlackClient) getActivityInfo() *bridgev2.ChatInfo {
	return &bridgev2.ChatInfo{
		Name: ptr.Ptr("Activity"),
		Members: &bridgev2.ChatMemberList{
			MemberMap: bridgev2.ChatMemberMap{}.Set(bridgev2.ChatMember{EventSender: s.makeEventSender(s.UserID)}),
		},
		Type:        ptr.Ptr(database.RoomTypeDefault),
		ParentID:    ptr.Ptr(slackid.MakeTeamPortalID(s.TeamID)),
		CanBackfill: false,
	}
}

// activityMessagePostHandler returns a PostHandleFunc that updates the Activity room after a message event was
// handled in its channel portal, or nil if the Activity room is disabled.
func (s *SlackClient) activityMessagePostHandler(evt *slack.MessageEvent) func(context.Context, *bridgev2.Portal) {
	if !s.Main.Config.ActivityRoom {
		return nil
	}
	return func(ctx context.Context, portal *bridgev2.Portal) {
		s.applyActivityMessageEvent(ctx, portal, evt)
	}
}

// activityReactionPostHandler is activityMessagePostHandler for reaction_added (added) and reaction_removed events.
func (s *SlackClient) activityReactionPostHandler(evt *slack.ReactionEvent, added bool) func(context.Context, *bridgev2.Portal) {
	if !s.Main.Config.ActivityRoom {
		return nil
	}
	return func(_ context.Context, portal *bridgev2.Portal) {
		s.applyActivityReaction(portal, evt, added)
	}
}

// queueActivityBackfill handles messages that a forward backfill brought in after a disconnection.
func (s *SlackClient) queueActivityBackfill(ctx context.Context, portal *bridgev2.Portal, channelID string, messages []slack.Message) {
	for i := range messages {
		evt := (*slack.MessageEvent)(&messages[i])
		evt.Channel = channelID
		log := zerolog.Ctx(ctx).With().
			Str("message_id", string(slackid.MakeMessageID(s.TeamID, channelID, evt.Timestamp))).
			Logger()
		s.applyActivityMessageEvent(log.WithContext(ctx), portal, evt)
	}
}

func (s *SlackClient) applyActivityMessageEvent(ctx context.Context, portal *bridgev2.Portal, evt *slack.MessageEvent) {
	ops := planActivityMessageEvent(s.TeamID, s.UserID, evt, func(msg *slack.Msg) activityMatch {
		return s.classifyActivityMessage(ctx, portal, evt.Channel, msg)
	})
	for _, op := range ops {
		s.UserLogin.QueueRemoteEvent(s.makeActivityEvent(portal, evt.Channel, op))
	}
}

func (s *SlackClient) applyActivityReaction(portal *bridgev2.Portal, evt *slack.ReactionEvent, added bool) {
	if !isActivityReaction(evt.Item, evt.ItemUser, evt.User, s.UserID) {
		return
	}
	msgID := slackid.MakeMessageID(s.TeamID, evt.Item.Channel, evt.Item.Timestamp)
	itemID := slackid.MakeActivityReactionID(msgID, evt.User, evt.Reaction)
	if !added {
		s.UserLogin.QueueRemoteEvent(s.makeActivityRemoveEvent(itemID))
		return
	}
	item := &activityItem{
		Portal:    portal,
		ChannelID: evt.Item.Channel,
		Message:   &slack.Msg{Timestamp: evt.Item.Timestamp},
		Reaction:  evt.Reaction,
	}
	s.UserLogin.QueueRemoteEvent(s.makeActivityItemEvent(bridgev2.RemoteEventMessage, itemID, s.makeEventSender(evt.User), evt.EventTimestamp, item))
}

func (s *SlackClient) classifyActivityMessage(ctx context.Context, portal *bridgev2.Portal, channelID string, msg *slack.Msg) activityMatch {
	return classifyMessage(channelID, msg, s.UserID, func(userGroupID string) bool {
		_, users, err := s.GetUserGroupInfoForMention(ctx, userGroupID)
		if err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Str("user_group_id", userGroupID).
				Msg("Failed to get user group members for the Activity room")
			return false
		}
		return slices.Contains(users, s.UserID)
	}, func(threadTS string) bool {
		threadRoot := slackid.MakeMessageID(s.TeamID, channelID, threadTS)
		replied, err := s.Main.DB.HasThreadMessageFromSender(ctx, s.Main.br.ID, portal.PortalKey, threadRoot, slackid.MakeUserID(s.TeamID, s.UserID))
		if err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Str("thread_root_id", string(threadRoot)).
				Msg("Failed to check own replies in a thread for the Activity room")
			return false
		}
		return replied
	})
}

// makeActivityEvent turns an activityOp into a remote event for the Activity portal.
func (s *SlackClient) makeActivityEvent(portal *bridgev2.Portal, channelID string, op activityOp) bridgev2.RemoteEvent {
	if op.Kind == activityOpRemove {
		return s.makeActivityRemoveEvent(op.ItemID)
	}
	item := &activityItem{Portal: portal, ChannelID: channelID, Message: op.Message, Match: op.Match}
	author := s.makeEventSender(cmp.Or(op.Message.User, op.Message.BotID))
	switch op.Kind {
	case activityOpUpdate:
		return s.makeActivityItemEvent(bridgev2.RemoteEventEdit, op.ItemID, bridgev2.EventSender{ForceEditOrigSender: true}, "", item)
	case activityOpUpsert:
		return s.makeActivityItemEvent(bridgev2.RemoteEventMessageUpsert, op.ItemID, author, op.Message.Timestamp, item)
	default:
		return s.makeActivityItemEvent(bridgev2.RemoteEventMessage, op.ItemID, author, op.Message.Timestamp, item)
	}
}

func (s *SlackClient) activityEventMeta(evtType bridgev2.RemoteEventType, itemID networkid.MessageID, sender bridgev2.EventSender, ts string) simplevent.EventMeta {
	meta := simplevent.EventMeta{
		Type:         evtType,
		PortalKey:    s.makeActivityPortalKey(),
		Sender:       sender,
		CreatePortal: evtType == bridgev2.RemoteEventMessage || evtType == bridgev2.RemoteEventMessageUpsert,
		LogContext: func(c zerolog.Context) zerolog.Context {
			return c.Str("activity_item_id", string(itemID))
		},
	}
	if ts != "" {
		meta.Timestamp = slackid.ParseSlackTimestamp(ts)
		meta.StreamOrder = meta.Timestamp.UnixMicro()
	}
	return meta
}

// makeActivityItemEvent makes the event that sends (RemoteEventMessage), upserts (RemoteEventMessageUpsert) or edits
// (RemoteEventEdit) an Activity item.
func (s *SlackClient) makeActivityItemEvent(
	evtType bridgev2.RemoteEventType,
	itemID networkid.MessageID,
	sender bridgev2.EventSender,
	ts string,
	item *activityItem,
) *simplevent.Message[*activityItem] {
	evt := &simplevent.Message[*activityItem]{
		EventMeta:          s.activityEventMeta(evtType, itemID, sender, ts),
		Data:               item,
		ID:                 itemID,
		TargetMessage:      itemID,
		ConvertMessageFunc: s.convertActivityItem,
		ConvertEditFunc:    s.convertActivityItemEdit,
	}
	if evtType == bridgev2.RemoteEventMessageUpsert {
		evt.HandleExistingFunc = func(_ context.Context, _ *bridgev2.Portal, _ bridgev2.MatrixAPI, _ []*database.Message, item *activityItem) (bridgev2.UpsertResult, error) {
			edit := s.makeActivityItemEvent(bridgev2.RemoteEventEdit, itemID, bridgev2.EventSender{ForceEditOrigSender: true}, "", item)
			return bridgev2.UpsertResult{SubEvents: []bridgev2.RemoteEvent{edit}}, nil
		}
	}
	return evt
}

// makeActivityRemoveEvent redacts an Activity item. It has no sender, so the bridge bot redacts.
func (s *SlackClient) makeActivityRemoveEvent(itemID networkid.MessageID) *simplevent.MessageRemove {
	return &simplevent.MessageRemove{
		EventMeta:     s.activityEventMeta(bridgev2.RemoteEventMessageRemove, itemID, bridgev2.EventSender{}, ""),
		TargetMessage: itemID,
	}
}

func (s *SlackClient) convertActivityItem(ctx context.Context, _ *bridgev2.Portal, _ bridgev2.MatrixAPI, item *activityItem) (*bridgev2.ConvertedMessage, error) {
	return &bridgev2.ConvertedMessage{Parts: []*bridgev2.ConvertedMessagePart{s.renderActivityItem(ctx, item)}}, nil
}

func (s *SlackClient) convertActivityItemEdit(ctx context.Context, _ *bridgev2.Portal, _ bridgev2.MatrixAPI, existing []*database.Message, item *activityItem) (*bridgev2.ConvertedEdit, error) {
	return &bridgev2.ConvertedEdit{
		ModifiedParts: []*bridgev2.ConvertedEditPart{s.renderActivityItem(ctx, item).ToEditPart(existing[0])},
	}, nil
}

// renderActivityItem renders an Activity item: a header with the channel and the reason, a quote of the original
// message, and a link to it.
func (s *SlackClient) renderActivityItem(ctx context.Context, item *activityItem) *bridgev2.ConvertedMessagePart {
	msg := item.Message
	if item.Reaction != "" {
		msg = s.fetchActivityReactionTarget(ctx, item.Portal, item.ChannelID, msg.Timestamp)
	}
	quoteHTML, messageURL := s.Main.MsgConv.QuoteToMatrix(ctx, s.UserLogin, item.ChannelID, msg)
	var out strings.Builder
	out.WriteString("<p>")
	out.WriteString(s.activityChannelHTML(item.Portal))
	out.WriteString(" · ")
	out.WriteString(s.activityReasonHTML(ctx, item))
	out.WriteString("</p>")
	if quoteHTML != "" {
		out.WriteString("<blockquote>")
		out.WriteString(quoteHTML)
		out.WriteString("</blockquote>")
	}
	if messageURL != "" {
		_, _ = fmt.Fprintf(&out, `<p><a href="%s">View message</a></p>`, html.EscapeString(messageURL))
	}
	content := format.HTMLToContent(out.String())
	content.Mentions = &event.Mentions{}
	if item.Reaction == "" && msg.Username != "" {
		content.BeeperPerMessageProfile = &event.BeeperPerMessageProfile{ID: msg.Username, Displayname: msg.Username}
	}
	return &bridgev2.ConvertedMessagePart{Type: event.EventMessage, Content: &content}
}

func (s *SlackClient) activityChannelHTML(portal *bridgev2.Portal) string {
	name := html.EscapeString(cmp.Or(portal.Name, "Unnamed conversation"))
	if portal.MXID == "" {
		return name
	}
	roomURL := portal.MXID.URI(s.Main.br.Bot.GetMXID().Homeserver()).MatrixToURL()
	return fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(roomURL), name)
}

func (s *SlackClient) activityReasonHTML(ctx context.Context, item *activityItem) string {
	if item.Reaction != "" {
		emoji, isImage := s.GetEmoji(ctx, item.Reaction)
		if isImage {
			// Same inline emoticon as custom emoji in bridged message bodies (msgconv renderRichTextSectionElements).
			shortcode := html.EscapeString(fmt.Sprintf(":%s:", item.Reaction))
			return fmt.Sprintf(`reacted <img data-mx-emoticon src="%s" alt="%s" title="%s" height="32"/> to your message`,
				html.EscapeString(emoji), shortcode, shortcode)
		}
		return "reacted " + html.EscapeString(emoji) + " to your message"
	}
	switch item.Match.Reason {
	case activityMention:
		return "mentioned you"
	case activityUserGroup:
		name, _, err := s.GetUserGroupInfoForMention(ctx, item.Match.Target)
		if err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Str("user_group_id", item.Match.Target).
				Msg("Failed to get user group name for the Activity room")
		}
		return "mentioned @" + html.EscapeString(strings.TrimPrefix(name, "@"))
	case activityBroadcast:
		return "@" + html.EscapeString(item.Match.Target)
	case activityThreadReply:
		return "replied to a thread"
	default:
		return ""
	}
}

// fetchActivityReactionTarget fetches the user's reacted message so that its reaction item can quote it. If the
// fetch fails, it returns a message with only the ts, and the item has no quote.
func (s *SlackClient) fetchActivityReactionTarget(ctx context.Context, portal *bridgev2.Portal, channelID, ts string) *slack.Msg {
	fallback := &slack.Msg{Timestamp: ts}
	cli := s.Client
	if cli == nil {
		return fallback
	}
	log := zerolog.Ctx(ctx).With().Str("channel_id", channelID).Str("message_ts", ts).Logger()
	// conversations.replies may return the thread parent before the reacted reply, so allow two messages.
	params := slack.GetConversationHistoryParameters{ChannelID: channelID, Latest: ts, Oldest: ts, Inclusive: true, Limit: 2}
	var resp *slack.GetConversationHistoryResponse
	var err error
	dbMsg, dbErr := s.UserLogin.Bridge.DB.Message.GetFirstPartByID(ctx, portal.Receiver, slackid.MakeMessageID(s.TeamID, channelID, ts))
	if dbErr != nil {
		log.Warn().Err(dbErr).Msg("Failed to get reacted message from the database for the Activity room")
	}
	if dbMsg != nil && dbMsg.ThreadRoot != "" {
		if _, _, threadTS, ok := slackid.ParseMessageID(dbMsg.ThreadRoot); ok {
			resp, err = cli.GetConversationRepliesContext(ctx, &slack.GetConversationRepliesParameters{
				GetConversationHistoryParameters: params,
				Timestamp:                        threadTS,
			})
		}
	}
	if resp == nil && err == nil {
		resp, err = cli.GetConversationHistoryContext(ctx, &params)
	}
	if err != nil {
		log.Warn().Err(err).Msg("Failed to fetch reacted message for the Activity room")
		return fallback
	}
	for i := range resp.Messages {
		if resp.Messages[i].Timestamp == ts {
			return &resp.Messages[i].Msg
		}
	}
	return fallback
}
