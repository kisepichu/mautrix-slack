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
	"strings"
	"testing"

	"github.com/slack-go/slack"
	"github.com/stretchr/testify/assert"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"go.mau.fi/mautrix-slack/pkg/slackid"
)

const activityTestSelf = "U0SELF"

func activityTestMsg(user, text string) *slack.Msg {
	return &slack.Msg{User: user, Text: text, Timestamp: "1700000100.000100"}
}

func activityTestReply(user, text, parentUser string) *slack.Msg {
	msg := activityTestMsg(user, text)
	msg.ThreadTimestamp = "1700000000.000100"
	msg.ParentUserId = parentUser
	return msg
}

func activityTestParent() *slack.Msg {
	msg := activityTestMsg("U0OTHER", "question")
	msg.Timestamp = "1700000000.000100"
	msg.ThreadTimestamp = "1700000000.000100"
	return msg
}

func activityTestBotMsg(text string) *slack.Msg {
	msg := activityTestMsg("", text)
	msg.BotID = "B0BOT"
	msg.SubType = slack.MsgSubTypeBotMessage
	return msg
}

func activityTestJoin() *slack.Msg {
	msg := activityTestMsg("U0OTHER", "<!here>")
	msg.SubType = slack.MsgSubTypeChannelJoin
	return msg
}

func TestClassifyMessage(t *testing.T) {
	inUserGroup := func(groupID string) bool { return groupID == "S0MINE" }
	noReplies := func(string) bool { return false }
	repliedInThread := func(threadTS string) bool { return threadTS == "1700000000.000100" }
	mention := activityMatch{Reason: activityMention}
	cases := []struct {
		name    string
		channel string
		msg     *slack.Msg
		replied func(string) bool
		want    activityMatch
	}{
		{"mention", "C0CHAN", activityTestMsg("U0OTHER", "hi <@U0SELF>"), noReplies, mention},
		{"mention with label", "C0CHAN", activityTestMsg("U0OTHER", "hi <@U0SELF|me>"), noReplies, mention},
		{"mention of someone else", "C0CHAN", activityTestMsg("U0OTHER", "hi <@U0THIRD>"), noReplies, activityMatch{}},
		{"bot message mention", "C0CHAN", activityTestBotMsg("build failed <@U0SELF>"), noReplies, mention},
		{"own user group", "C0CHAN", activityTestMsg("U0OTHER", "<!subteam^S0MINE|@team> look"), noReplies, activityMatch{Reason: activityUserGroup, Target: "S0MINE"}},
		{"other user group", "C0CHAN", activityTestMsg("U0OTHER", "<!subteam^S0OTHER|@other> look"), noReplies, activityMatch{}},
		{"here", "C0CHAN", activityTestMsg("U0OTHER", "<!here> standup"), noReplies, activityMatch{Reason: activityBroadcast, Target: "here"}},
		{"channel with label", "C0CHAN", activityTestMsg("U0OTHER", "<!channel|channel> news"), noReplies, activityMatch{Reason: activityBroadcast, Target: "channel"}},
		{"everyone", "C0CHAN", activityTestMsg("U0OTHER", "<!everyone> hi"), noReplies, activityMatch{Reason: activityBroadcast, Target: "everyone"}},
		{"date token is not a broadcast", "C0CHAN", activityTestMsg("U0OTHER", "<!date^1700000000^{date}|today>"), noReplies, activityMatch{}},
		{"mention beats user group and broadcast", "C0CHAN", activityTestMsg("U0OTHER", "<!here> <!subteam^S0MINE> <@U0SELF>"), noReplies, mention},
		{"user group beats broadcast", "C0CHAN", activityTestMsg("U0OTHER", "<!here> <!subteam^S0MINE>"), noReplies, activityMatch{Reason: activityUserGroup, Target: "S0MINE"}},
		{"broadcast beats thread reply", "C0CHAN", activityTestReply("U0OTHER", "<!here>", activityTestSelf), noReplies, activityMatch{Reason: activityBroadcast, Target: "here"}},
		{"reply in own thread", "C0CHAN", activityTestReply("U0OTHER", "ok", activityTestSelf), noReplies, activityMatch{Reason: activityThreadReply}},
		{"reply in a thread self replied in", "C0CHAN", activityTestReply("U0OTHER", "ok", "U0THIRD"), repliedInThread, activityMatch{Reason: activityThreadReply}},
		{"reply in an unrelated thread", "C0CHAN", activityTestReply("U0OTHER", "ok", "U0THIRD"), noReplies, activityMatch{}},
		{"thread parent is not a reply", "C0CHAN", activityTestParent(), repliedInThread, activityMatch{}},
		{"own message", "C0CHAN", activityTestMsg(activityTestSelf, "<@U0SELF> note to self"), noReplies, activityMatch{}},
		{"1:1 DM", "D0DM", activityTestMsg("U0OTHER", "<@U0SELF>"), noReplies, activityMatch{}},
		{"group DM", "G0MPIM", activityTestMsg("U0OTHER", "<@U0SELF>"), noReplies, mention},
		{"channel join is not a message", "C0CHAN", activityTestJoin(), noReplies, activityMatch{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, classifyMessage(tc.channel, tc.msg, activityTestSelf, inUserGroup, tc.replied))
		})
	}
}

func TestIsActivityReaction(t *testing.T) {
	msgItem := func(channel string) slack.ReactionItem {
		return slack.ReactionItem{Type: "message", Channel: channel, Timestamp: "1700000000.000100"}
	}
	assert.True(t, isActivityReaction(msgItem("C0CHAN"), activityTestSelf, "U0OTHER", activityTestSelf), "someone reacted to own message")
	assert.False(t, isActivityReaction(msgItem("C0CHAN"), activityTestSelf, activityTestSelf, activityTestSelf), "own reaction to own message")
	assert.False(t, isActivityReaction(msgItem("C0CHAN"), "U0THIRD", "U0OTHER", activityTestSelf), "reaction to someone else's message")
	assert.False(t, isActivityReaction(slack.ReactionItem{Type: "file", File: "F0FILE"}, activityTestSelf, "U0OTHER", activityTestSelf), "reaction to a file")
	assert.False(t, isActivityReaction(msgItem("D0DM"), activityTestSelf, "U0OTHER", activityTestSelf), "reaction in a 1:1 DM")
}

func TestPlanActivityEdit(t *testing.T) {
	mention := activityMatch{Reason: activityMention}
	none := activityMatch{}
	cases := []struct {
		name string
		prev *activityMatch
		next activityMatch
		want activityEditAction
	}{
		{"mention added", &none, mention, activityEditCreate},
		{"still qualifies", &mention, mention, activityEditUpdate},
		{"previous unknown, qualifies", nil, mention, activityEditUpdate},
		{"mention removed", &mention, none, activityEditRemove},
		{"previous unknown, does not qualify", nil, none, activityEditRemove},
		{"never qualified", &none, none, activityEditNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, planActivityEdit(tc.prev, tc.next))
		})
	}
}

func TestPlanActivityMessageEvent(t *testing.T) {
	const ts = "1700000100.000100"
	classify := func(msg *slack.Msg) activityMatch {
		if strings.Contains(msg.Text, "<@U0SELF>") {
			return activityMatch{Reason: activityMention}
		}
		return activityMatch{}
	}
	plan := func(evt *slack.MessageEvent) []activityOp {
		return planActivityMessageEvent("T0TEAM", activityTestSelf, evt, classify)
	}
	msgID := slackid.MakeMessageID("T0TEAM", "C0CHAN", ts)
	itemID := slackid.MakeActivityMessageID(msgID)
	content := func(text string) *slack.Msg {
		return &slack.Msg{User: "U0OTHER", Text: text, Timestamp: ts}
	}
	changed := func(prev, next *slack.Msg) *slack.MessageEvent {
		return &slack.MessageEvent{
			Msg:             slack.Msg{Channel: "C0CHAN", SubType: slack.MsgSubTypeMessageChanged},
			SubMessage:      next,
			PreviousMessage: prev,
		}
	}
	ownWithReaction := &slack.Msg{User: activityTestSelf, Timestamp: ts, Reactions: []slack.ItemReaction{
		{Name: "tada", Users: []string{"U0OTHER", activityTestSelf}},
	}}
	mention := activityMatch{Reason: activityMention}

	t.Run("new message that qualifies", func(t *testing.T) {
		evt := &slack.MessageEvent{Msg: slack.Msg{Channel: "C0CHAN", User: "U0OTHER", Text: "hi <@U0SELF>", Timestamp: ts}}
		assert.Equal(t, []activityOp{{Kind: activityOpCreate, ItemID: itemID, Message: &evt.Msg, Match: mention}}, plan(evt))
	})
	t.Run("new message that does not qualify", func(t *testing.T) {
		evt := &slack.MessageEvent{Msg: slack.Msg{Channel: "C0CHAN", User: "U0OTHER", Text: "hi", Timestamp: ts}}
		assert.Empty(t, plan(evt))
	})
	t.Run("edit adds a mention", func(t *testing.T) {
		next := content("hi <@U0SELF>")
		assert.Equal(t, []activityOp{{Kind: activityOpUpsert, ItemID: itemID, Message: next, Match: mention}}, plan(changed(content("hi"), next)))
	})
	t.Run("edit changes the text and keeps the mention", func(t *testing.T) {
		next := content("hello <@U0SELF>")
		assert.Equal(t, []activityOp{{Kind: activityOpUpdate, ItemID: itemID, Message: next, Match: mention}}, plan(changed(content("hi <@U0SELF>"), next)))
	})
	t.Run("edit that keeps the text", func(t *testing.T) {
		assert.Empty(t, plan(changed(content("hi <@U0SELF>"), content("hi <@U0SELF>"))))
	})
	t.Run("edit without previous message", func(t *testing.T) {
		next := content("hi <@U0SELF>")
		assert.Equal(t, []activityOp{{Kind: activityOpUpdate, ItemID: itemID, Message: next, Match: mention}}, plan(changed(nil, next)))
	})
	t.Run("edit removes the mention", func(t *testing.T) {
		assert.Equal(t, []activityOp{{Kind: activityOpRemove, ItemID: itemID}}, plan(changed(content("hi <@U0SELF>"), content("hi"))))
	})
	t.Run("edit that never qualified", func(t *testing.T) {
		assert.Empty(t, plan(changed(content("hi"), content("hello"))))
	})
	t.Run("deleted own message with reactions", func(t *testing.T) {
		evt := &slack.MessageEvent{
			Msg:             slack.Msg{Channel: "C0CHAN", SubType: slack.MsgSubTypeMessageDeleted, DeletedTimestamp: ts},
			PreviousMessage: ownWithReaction,
		}
		assert.Equal(t, []activityOp{
			{Kind: activityOpRemove, ItemID: itemID},
			{Kind: activityOpRemove, ItemID: slackid.MakeActivityReactionID(msgID, "U0OTHER", "tada")},
		}, plan(evt))
	})
	t.Run("deleted message of someone else", func(t *testing.T) {
		prev := content("hi <@U0SELF>")
		prev.Reactions = []slack.ItemReaction{{Name: "tada", Users: []string{activityTestSelf}}}
		evt := &slack.MessageEvent{
			Msg:             slack.Msg{Channel: "C0CHAN", SubType: slack.MsgSubTypeMessageDeleted, DeletedTimestamp: ts},
			PreviousMessage: prev,
		}
		assert.Equal(t, []activityOp{{Kind: activityOpRemove, ItemID: itemID}}, plan(evt))
	})
	t.Run("tombstone", func(t *testing.T) {
		evt := changed(ownWithReaction, &slack.Msg{SubType: "tombstone", Timestamp: ts, Text: "This message was deleted."})
		assert.Equal(t, []activityOp{
			{Kind: activityOpRemove, ItemID: itemID},
			{Kind: activityOpRemove, ItemID: slackid.MakeActivityReactionID(msgID, "U0OTHER", "tada")},
		}, plan(evt))
	})
	t.Run("deleted own message in a 1:1 DM", func(t *testing.T) {
		evt := &slack.MessageEvent{
			Msg:             slack.Msg{Channel: "D0DM", SubType: slack.MsgSubTypeMessageDeleted, DeletedTimestamp: ts},
			PreviousMessage: ownWithReaction,
		}
		assert.Empty(t, plan(evt))
	})
}

func TestActivityFloors(t *testing.T) {
	var floors activityFloors
	key := networkid.PortalKey{ID: "T0TEAM-C0CHAN"}
	assert.False(t, floors.isAfter(key, "1700000000.000100"), "no floor recorded")
	floors.set(key, "999999999.000000")
	assert.True(t, floors.isAfter(key, "1000000000.000000"), "compares numerically, not as strings")
	assert.False(t, floors.isAfter(key, "999999999.000000"), "equal to the floor")
	assert.False(t, floors.isAfter(networkid.PortalKey{ID: "T0TEAM-C0OTHER"}, "1000000000.000000"), "other portal")
}

func TestActivityFloorsPending(t *testing.T) {
	var floors activityFloors
	key := networkid.PortalKey{ID: "T0TEAM-C0CHAN"}
	other := networkid.PortalKey{ID: "T0TEAM-C0OTHER"}
	assert.Empty(t, floors.takePending(key), "nothing pending")

	// With batch sending, thread fetches add their replies before the main timeline's callback takes everything.
	mainMsg := slack.Message{Msg: slack.Msg{Timestamp: "1700000100.000100"}}
	reply := slack.Message{Msg: slack.Msg{Timestamp: "1700000200.000100", ThreadTimestamp: "1700000100.000100"}}
	floors.addPending(key, []slack.Message{mainMsg})
	floors.addPending(key, []slack.Message{reply})
	floors.addPending(other, []slack.Message{mainMsg})

	assert.Equal(t, []slack.Message{mainMsg, reply}, floors.takePending(key))
	assert.Empty(t, floors.takePending(key), "taken messages are forgotten")
	assert.Equal(t, []slack.Message{mainMsg}, floors.takePending(other), "other portals keep theirs")
}
