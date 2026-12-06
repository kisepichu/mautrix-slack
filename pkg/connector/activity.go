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
	"regexp"
	"strings"
	"sync"

	"github.com/slack-go/slack"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"go.mau.fi/mautrix-slack/pkg/slackid"
)

// activityReason is why a message shows up in the Activity room.
type activityReason int

const (
	activityNone        activityReason = iota
	activityMention                    // <@self>
	activityUserGroup                  // <!subteam^…> with self as a member
	activityBroadcast                  // <!channel>, <!here>, <!everyone>
	activityThreadReply                // reply in a thread the user started or replied in
)

// activityMatch is the result of classifying a message for the Activity room.
type activityMatch struct {
	Reason activityReason
	// Target is the user group ID for activityUserGroup, and "channel", "here" or "everyone" for activityBroadcast.
	Target string
}

func (m activityMatch) qualifies() bool {
	return m.Reason != activityNone
}

// slackMentionTokenRegex matches <@U…>, <!subteam^S…>, <!channel> and similar tokens, with an optional |label.
var slackMentionTokenRegex = regexp.MustCompile(`<([@!])([^>|]+)(?:\|[^>]*)?>`)

// isIMChannel reports whether a channel ID is a 1:1 DM.
func isIMChannel(channelID string) bool {
	return strings.HasPrefix(channelID, "D")
}

// classifyMessage decides whether a message produces an Activity item.
// inUserGroup reports whether self is a member of a user group.
// repliedInThread reports whether the bridge has a message from self in the thread with the given parent ts.
// Both are only called when their answer can change the result.
func classifyMessage(
	channelID string,
	msg *slack.Msg,
	selfID string,
	inUserGroup func(userGroupID string) bool,
	repliedInThread func(threadTS string) bool,
) activityMatch {
	if msg.User == selfID || isIMChannel(channelID) || getMessageEventType(msg) != bridgev2.RemoteEventMessage {
		return activityMatch{}
	}
	var mentionsSelf bool
	var userGroups []string
	var broadcast string
	for _, token := range slackMentionTokenRegex.FindAllStringSubmatch(msg.Text, -1) {
		sigil, content := token[1], token[2]
		if sigil == "@" {
			mentionsSelf = mentionsSelf || content == selfID
		} else if groupID, ok := strings.CutPrefix(content, "subteam^"); ok {
			userGroups = append(userGroups, groupID)
		} else if broadcast == "" && (content == "channel" || content == "here" || content == "everyone") {
			broadcast = content
		}
	}
	if mentionsSelf {
		return activityMatch{Reason: activityMention}
	}
	for _, groupID := range userGroups {
		if inUserGroup(groupID) {
			return activityMatch{Reason: activityUserGroup, Target: groupID}
		}
	}
	if broadcast != "" {
		return activityMatch{Reason: activityBroadcast, Target: broadcast}
	}
	isReply := msg.ThreadTimestamp != "" && msg.ThreadTimestamp != msg.Timestamp
	if isReply && (msg.ParentUserId == selfID || repliedInThread(msg.ThreadTimestamp)) {
		return activityMatch{Reason: activityThreadReply}
	}
	return activityMatch{}
}

// isActivityReaction reports whether a reaction produces an Activity item: a message reaction by someone else to a
// message by self, outside 1:1 DMs.
func isActivityReaction(item slack.ReactionItem, itemUser, reactor, selfID string) bool {
	return item.Type == "message" && itemUser == selfID && reactor != selfID && !isIMChannel(item.Channel)
}

// activityEditAction is what an edit of the original message does to its Activity item.
type activityEditAction int

const (
	activityEditNone   activityEditAction = iota
	activityEditCreate                    // upsert: create, or edit if it exists
	activityEditUpdate                    // edit; ignored if the item does not exist
	activityEditRemove                    // remove; ignored if the item does not exist
)

// planActivityEdit decides what an edit of the original does to its item. prev is nil when the event has no
// previous_message. An unknown previous content never creates an item, so editing an old message does not add an
// item for it.
func planActivityEdit(prev *activityMatch, next activityMatch) activityEditAction {
	prevQualifies := prev == nil || prev.qualifies()
	switch {
	case next.qualifies() && !prevQualifies:
		return activityEditCreate
	case next.qualifies():
		return activityEditUpdate
	case prevQualifies:
		return activityEditRemove
	default:
		return activityEditNone
	}
}

// activityOpKind is what an activityOp does to an Activity item.
type activityOpKind int

const (
	activityOpCreate activityOpKind = iota // send a new item; ignored if it exists
	activityOpUpsert                       // send a new item, or edit it if it exists
	activityOpUpdate                       // edit the item; ignored if it does not exist
	activityOpRemove                       // redact the item; ignored if it does not exist
)

// activityOp is one change to the Activity room caused by a Slack message event.
type activityOp struct {
	Kind   activityOpKind
	ItemID networkid.MessageID
	// Message and Match are the item's content. They are unset for activityOpRemove.
	Message *slack.Msg
	Match   activityMatch
}

// planActivityMessageEvent decides what a Slack message event does to the Activity room. classify is classifyMessage
// bound to the event's channel. 1:1 DMs never have items, so their events change nothing.
func planActivityMessageEvent(teamID, selfID string, evt *slack.MessageEvent, classify func(*slack.Msg) activityMatch) []activityOp {
	if isIMChannel(evt.Channel) {
		return nil
	}
	switch {
	case evt.SubType == slack.MsgSubTypeMessageDeleted:
		return activityRemoveOps(teamID, selfID, evt.Channel, evt.DeletedTimestamp, evt.PreviousMessage)
	case isTombstoneChange(evt):
		return activityRemoveOps(teamID, selfID, evt.Channel, evt.SubMessage.Timestamp, evt.PreviousMessage)
	case evt.SubType == slack.MsgSubTypeMessageChanged:
		if evt.SubMessage == nil {
			return nil
		}
		var prev *activityMatch
		if evt.PreviousMessage != nil {
			prevMatch := classify(evt.PreviousMessage)
			prev = &prevMatch
		}
		next := classify(evt.SubMessage)
		itemID := slackid.MakeActivityMessageID(slackid.MakeMessageID(teamID, evt.Channel, evt.SubMessage.Timestamp))
		switch planActivityEdit(prev, next) {
		case activityEditCreate:
			return []activityOp{{Kind: activityOpUpsert, ItemID: itemID, Message: evt.SubMessage, Match: next}}
		case activityEditUpdate:
			if evt.PreviousMessage != nil && evt.PreviousMessage.Text == evt.SubMessage.Text {
				// The item only quotes the text, so edits that keep it (such as added link previews) change nothing.
				return nil
			}
			return []activityOp{{Kind: activityOpUpdate, ItemID: itemID, Message: evt.SubMessage, Match: next}}
		case activityEditRemove:
			return []activityOp{{Kind: activityOpRemove, ItemID: itemID}}
		default:
			return nil
		}
	default:
		match := classify(&evt.Msg)
		if !match.qualifies() {
			return nil
		}
		itemID := slackid.MakeActivityMessageID(slackid.MakeMessageID(teamID, evt.Channel, evt.Timestamp))
		return []activityOp{{Kind: activityOpCreate, ItemID: itemID, Message: &evt.Msg, Match: match}}
	}
}

// activityRemoveOps removes the item of a deleted message and, if it was the user's message, the items of the
// reactions it had.
func activityRemoveOps(teamID, selfID, channelID, ts string, previous *slack.Msg) []activityOp {
	msgID := slackid.MakeMessageID(teamID, channelID, ts)
	ops := []activityOp{{Kind: activityOpRemove, ItemID: slackid.MakeActivityMessageID(msgID)}}
	if previous == nil || previous.User != selfID {
		return ops
	}
	for _, reaction := range previous.Reactions {
		for _, user := range reaction.Users {
			if user != selfID {
				ops = append(ops, activityOp{Kind: activityOpRemove, ItemID: slackid.MakeActivityReactionID(msgID, user, reaction.Name)})
			}
		}
	}
	return ops
}

// activityFloors remembers, per portal, the timestamp of the newest bridged message when a forward backfill started.
// Backfilled messages newer than it were missed while disconnected and produce Activity items. It also holds those
// messages until the backfill's callback queues their items. The zero value is ready to use.
type activityFloors struct {
	lock    sync.Mutex
	floors  map[networkid.PortalKey]string
	pending map[networkid.PortalKey][]slack.Message
}

func (f *activityFloors) set(key networkid.PortalKey, ts string) {
	f.lock.Lock()
	defer f.lock.Unlock()
	if f.floors == nil {
		f.floors = make(map[networkid.PortalKey]string)
	}
	f.floors[key] = ts
}

// isAfter reports whether ts is newer than the portal's floor. It is false for portals without a floor.
func (f *activityFloors) isAfter(key networkid.PortalKey, ts string) bool {
	f.lock.Lock()
	floor, ok := f.floors[key]
	f.lock.Unlock()
	return ok && slackTimestampAfter(ts, floor)
}

// addPending keeps backfilled messages of a portal until takePending returns them.
func (f *activityFloors) addPending(key networkid.PortalKey, messages []slack.Message) {
	if len(messages) == 0 {
		return
	}
	f.lock.Lock()
	defer f.lock.Unlock()
	if f.pending == nil {
		f.pending = make(map[networkid.PortalKey][]slack.Message)
	}
	f.pending[key] = append(f.pending[key], messages...)
}

// takePending returns and forgets the pending messages of a portal, in the order they were added.
func (f *activityFloors) takePending(key networkid.PortalKey) []slack.Message {
	f.lock.Lock()
	defer f.lock.Unlock()
	messages := f.pending[key]
	delete(f.pending, key)
	return messages
}
