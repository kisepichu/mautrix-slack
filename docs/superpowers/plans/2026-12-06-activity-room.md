# Activity Room Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add an optional per-login Activity room that collects mentions, reactions to the user's messages and replies in the user's threads, as specified in `docs/superpowers/specs/2026-12-06-activity-room-design.md`.

**Architecture:** Pure functions in `pkg/connector/activity.go` decide which Slack events produce, update or remove Activity items. `pkg/connector/activity_items.go` turns those decisions into bridgev2 remote events for a dedicated portal (`activity-<teamID>-<userID>`), queued from `EventMeta.PostHandleFunc` of the original event and from the forward-backfill `CompleteCallback`. bridgev2 handles sending, deduplication, edits and redactions.

**Tech Stack:** Go 1.26, mautrix-go bridgev2 v0.33.0 (`simplevent`), slack-go (beeper fork), testify.

## Global Constraints

- Branch `activity-room`, based on branch `user-token` at commit `a4dbfcc`. Remote `origin` = `kisepichu/mautrix-slack`, `upstream` = `mautrix/slack`.
- Never write information that identifies a real Slack workspace (workspace name, team or enterprise ID, channel names or IDs, people's names or IDs) in code, docs, commit messages, issues or pull requests. Tests use made-up IDs such as `T0TEAM`, `C0CHAN`, `U0SELF`, `U0OTHER`.
- When testing against Slack, write (send, edit, delete, react) only in a personal test workspace, or only in your own DM in any other workspace.
- Config option `activity_room`, bool, default `false`.
- Activity portal ID `activity-<teamID>-<userID>`; its receiver is always the login ID, regardless of `split_portals`.
- Item IDs: `activity-msg-<original message ID>` and `activity-reaction-<original message ID>-<reactor user ID>-<emoji name>`.
- Comparisons of Slack timestamps that this feature adds are numeric (`slackid.ParseSlackTimestamp` / `slackTimestampAfter`), never string comparisons. Existing upstream comparisons that the plan's code blocks carry over unchanged (`latestBridgedID < latestMessage` in `wrapChatResync`, `maxMsgID < msg.Timestamp` and `lastRead >= maxMsgID` in `FetchMessages`) stay as they are: this feature does not change upstream behaviour, and `ParseSlackTimestamp` returns the current time for input it cannot parse (such as `""`).
- Item text is English: `mentioned you`, `mentioned @<group handle>`, `@channel` / `@here` / `@everyone`, `replied to a thread`, `reacted <emoji> to your message`, `View message`. Room name `Activity`.
- Items carry an empty `m.mentions`.
- Format imports with `goimports -local go.mau.fi/mautrix-slack`. No `Msgf` with zerolog.
- libolm is not installed: every `go build`, `go vet`, `go test` and `go run` uses `-tags goolm`.
- `go test -tags goolm ./...` has one known failure before this work: `pkg/msgconv` `TestSlackBlocksToMatrixMessageMention` panics (upstream, untouched here). Every other package must pass.
- New files carry the AGPL license header with `Copyright (C) 2026 kisepichu`.
- Commit with `git commit --no-gpg-sign`. Commit messages follow upstream style (`<area>: <change>`).

## File Structure

| File | Task | Responsibility |
|---|---|---|
| `pkg/slackid/id.go` | 1 | Activity portal and item ID constructors |
| `pkg/slackid/id_test.go` | 1 | The IDs are rejected by `ParsePortalID` / `ParseMessageID` |
| `pkg/connector/activity.go` (new) | 1 | Pure decisions: classification, edit plan, message-event plan, backfill floors |
| `pkg/connector/activity_test.go` (new) | 1 | Table tests for the above |
| `pkg/connector/config.go`, `pkg/connector/example-config.yaml` | 1 | `activity_room` option |
| `pkg/connector/slackdb/thread.go` (new) | 2 | Query: does the user have a message in a thread |
| `pkg/msgconv/from-slack.go` | 2 | `QuoteToMatrix`: message text as HTML plus link to the bridged event |
| `pkg/connector/activity_items.go` (new) | 2 | Activity portal info, event construction, rendering, hooks' entry points |
| `pkg/connector/id.go` | 2 | `makeActivityPortalKey` |
| `pkg/connector/chatinfo.go` | 2 | `GetChatInfo` branch for the Activity portal |
| `pkg/connector/handlematrix.go` | 2 | Read receipts in the Activity room are a no-op |
| `pkg/connector/handleslack.go` | 2 | `PostHandleFunc` on message and reaction events; floor in `wrapChatResync` |
| `pkg/connector/backfill.go` | 2 | Forward backfill queues items for messages newer than the floor |
| `pkg/connector/client.go` | 2 | `activityFloors` field on `SlackClient` |
| `README.md` | 2 | Paragraph on `activity_room` |

---

### Task 1: Activity decisions, IDs and config option

**Files:**
- Modify: `pkg/slackid/id.go` (insert after `MakePortalKey`, which ends at line 122)
- Modify: `pkg/slackid/id_test.go`
- Create: `pkg/connector/activity.go`
- Create: `pkg/connector/activity_test.go`
- Modify: `pkg/connector/config.go:42` and `:138`
- Modify: `pkg/connector/example-config.yaml:60`

**Interfaces:**
- Consumes: `getMessageEventType`, `isTombstoneChange` (`pkg/connector/handleslack.go`), `slackTimestampAfter` (`pkg/connector/catchup.go`).
- Produces (used by Task 2):
  - `slackid.MakeActivityPortalID(teamID, userID string) networkid.PortalID`
  - `slackid.MakeActivityMessageID(messageID networkid.MessageID) networkid.MessageID`
  - `slackid.MakeActivityReactionID(messageID networkid.MessageID, userID, emoji string) networkid.MessageID`
  - `type activityReason int` with `activityNone`, `activityMention`, `activityUserGroup`, `activityBroadcast`, `activityThreadReply`
  - `type activityMatch struct { Reason activityReason; Target string }` and `func (m activityMatch) qualifies() bool`
  - `func classifyMessage(channelID string, msg *slack.Msg, selfID string, inUserGroup func(userGroupID string) bool, repliedInThread func(threadTS string) bool) activityMatch`
  - `func isActivityReaction(item slack.ReactionItem, itemUser, reactor, selfID string) bool`
  - `type activityOpKind int` with `activityOpCreate`, `activityOpUpsert`, `activityOpUpdate`, `activityOpRemove`
  - `type activityOp struct { Kind activityOpKind; ItemID networkid.MessageID; Message *slack.Msg; Match activityMatch }`
  - `func planActivityMessageEvent(teamID, selfID string, evt *slack.MessageEvent, classify func(*slack.Msg) activityMatch) []activityOp`
  - `type activityFloors struct` (zero value usable) with `set(key networkid.PortalKey, ts string)` and `isAfter(key networkid.PortalKey, ts string) bool`
  - `Config.ActivityRoom bool` (`yaml:"activity_room"`)

- [ ] **Step 1: Write the failing ID test**

Append to `pkg/slackid/id_test.go`, and add `"maunium.net/go/mautrix/bridgev2/networkid"` to its imports (third-party group, after testify):

```go
func TestActivityIDsAreNotChannelOrMessageIDs(t *testing.T) {
	teamID, channelID := ParsePortalID(MakeActivityPortalID("T0TEAM", "U0SELF"))
	assert.Empty(t, teamID)
	assert.Empty(t, channelID)

	msgID := MakeMessageID("T0TEAM", "C0CHAN", "1700000000.000100")
	for _, itemID := range []networkid.MessageID{
		MakeActivityMessageID(msgID),
		MakeActivityReactionID(msgID, "U0OTHER", "thumbsup"),
	} {
		_, _, _, ok := ParseMessageID(itemID)
		assert.False(t, ok, itemID)
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `go test -tags goolm ./pkg/slackid/ -run TestActivityIDs`
Expected: build failure, `undefined: MakeActivityPortalID`.

- [ ] **Step 3: Add the ID constructors**

Insert into `pkg/slackid/id.go` after `MakePortalKey` (after line 122):

```go

// MakeActivityPortalID returns the ID of a login's Activity portal. It has three dash-separated parts, so
// ParsePortalID returns empty team and channel IDs for it.
func MakeActivityPortalID(teamID, userID string) networkid.PortalID {
	return networkid.PortalID(fmt.Sprintf("activity-%s-%s", teamID, userID))
}

// MakeActivityMessageID returns the ID of the Activity item for a message. ParseMessageID rejects it.
func MakeActivityMessageID(messageID networkid.MessageID) networkid.MessageID {
	return "activity-msg-" + messageID
}

// MakeActivityReactionID returns the ID of the Activity item for a reaction. ParseMessageID rejects it.
func MakeActivityReactionID(messageID networkid.MessageID, userID, emoji string) networkid.MessageID {
	return networkid.MessageID(fmt.Sprintf("activity-reaction-%s-%s-%s", messageID, userID, emoji))
}
```

- [ ] **Step 4: Run it to verify it passes**

Run: `go test -tags goolm ./pkg/slackid/`
Expected: `ok  	go.mau.fi/mautrix-slack/pkg/slackid`

- [ ] **Step 5: Write the failing decision tests**

Create `pkg/connector/activity_test.go`:

```go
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
```

- [ ] **Step 6: Run them to verify they fail**

Run: `go test -tags goolm ./pkg/connector/ -run 'TestClassifyMessage|TestIsActivityReaction|TestPlanActivity|TestActivityFloors'`
Expected: build failure, `undefined: classifyMessage` (and the other new names).

- [ ] **Step 7: Implement the decisions**

Create `pkg/connector/activity.go`:

```go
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
// bound to the event's channel.
func planActivityMessageEvent(teamID, selfID string, evt *slack.MessageEvent, classify func(*slack.Msg) activityMatch) []activityOp {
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
// Backfilled messages newer than it were missed while disconnected and produce Activity items. The zero value is
// ready to use.
type activityFloors struct {
	lock   sync.Mutex
	floors map[networkid.PortalKey]string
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
```

- [ ] **Step 8: Run the tests to verify they pass**

Run: `go test -tags goolm ./pkg/connector/ -run 'TestClassifyMessage|TestIsActivityReaction|TestPlanActivity|TestActivityFloors' -v`
Expected: every subtest `PASS`, final line `ok  	go.mau.fi/mautrix-slack/pkg/connector`.

- [ ] **Step 9: Add the config option**

In `pkg/connector/config.go`, add after line 42 (`DMOnly                      bool `yaml:"dm_only"``):

```go
	ActivityRoom                bool `yaml:"activity_room"`
```

and in `upgradeConfig`, after line 138 (`helper.Copy(up.Bool, "dm_only")`):

```go
	helper.Copy(up.Bool, "activity_room")
```

In `pkg/connector/example-config.yaml`, insert after line 60 (`dm_only: false`):

```yaml
# Should each login get an "Activity" room under the workspace space, like the Activity panel of the Slack client?
# It collects mentions of you and your user groups, @channel/@here/@everyone, reactions to your messages,
# and replies in threads you started or replied in. 1:1 DMs are not included.
activity_room: false
```

- [ ] **Step 10: Build, vet, test and format**

Run: `go build -tags goolm ./... && go vet -tags goolm ./... && go test -tags goolm ./...`
Expected: no build or vet output; `ok` for `pkg/connector` and `pkg/slackid`; `pkg/msgconv` fails only with the known `TestSlackBlocksToMatrixMessageMention` panic.

Run: `go run golang.org/x/tools/cmd/goimports@latest -local go.mau.fi/mautrix-slack -l pkg/connector pkg/slackid`
Expected: no output.

- [ ] **Step 11: Commit**

```bash
git add pkg/slackid/id.go pkg/slackid/id_test.go pkg/connector/activity.go pkg/connector/activity_test.go pkg/connector/config.go pkg/connector/example-config.yaml
git commit --no-gpg-sign -m "connector: decide which Slack events produce Activity room items"
```

---

### Task 2: Activity portal, item rendering and hooks

**Files:**
- Create: `pkg/connector/slackdb/thread.go`
- Modify: `pkg/msgconv/from-slack.go` (insert after `slackTextToMatrix`, which ends at line 302)
- Create: `pkg/connector/activity_items.go`
- Modify: `pkg/connector/id.go` (append)
- Modify: `pkg/connector/chatinfo.go:450-459`
- Modify: `pkg/connector/handlematrix.go:371-376`
- Modify: `pkg/connector/handleslack.go:345-353` and `:625-631`
- Modify: `pkg/connector/backfill.go:107-135`
- Modify: `pkg/connector/client.go:159-162`
- Modify: `README.md` (append to the "User token login (this fork)" section, after line 33)

**Interfaces:**
- Consumes (from Task 1): everything listed under Task 1's "Produces".
- Consumes (existing): `SlackClient.makeEventSender`, `SlackClient.GetUserGroupInfoForMention`, `SlackClient.GetEmoji`, `msgconv.MessageConverter.GetMentionedMessageURL`, `mrkdwnToMatrixHtml`.
- Produces:
  - `func (db *SlackDB) HasThreadMessageFromSender(ctx context.Context, bridgeID networkid.BridgeID, portal networkid.PortalKey, threadRoot networkid.MessageID, sender networkid.UserID) (bool, error)`
  - `func (mc *MessageConverter) QuoteToMatrix(ctx context.Context, source *bridgev2.UserLogin, channelID string, msg *slack.Msg) (quoteHTML, messageURL string)`
  - `func (s *SlackClient) makeActivityPortalKey() networkid.PortalKey`
  - `func (s *SlackClient) getActivityInfo() *bridgev2.ChatInfo`
  - `func (s *SlackClient) activityMessagePostHandler(evt *slack.MessageEvent) func(context.Context, *bridgev2.Portal)`
  - `func (s *SlackClient) activityReactionPostHandler(evt *slack.ReactionEvent, added bool) func(context.Context, *bridgev2.Portal)`
  - `func (s *SlackClient) queueActivityBackfill(ctx context.Context, portal *bridgev2.Portal, channelID string, messages []slack.Message)`

There are no new unit tests in this task: its code renders content and wires bridgev2 events, and is checked by Task 3's manual run. The decisions it relies on are tested in Task 1.

- [ ] **Step 1: Add the thread query**

Create `pkg/connector/slackdb/thread.go`:

```go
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

package slackdb

import (
	"context"

	"maunium.net/go/mautrix/bridgev2/networkid"
)

const hasThreadMessageFromSenderQuery = `
	SELECT EXISTS(
		SELECT 1 FROM message
		WHERE bridge_id=$1 AND room_id=$2 AND room_receiver=$3 AND thread_root_id=$4 AND sender_id=$5
	)
`

// HasThreadMessageFromSender reports whether bridgev2's message table has a message from sender in the thread.
func (db *SlackDB) HasThreadMessageFromSender(
	ctx context.Context,
	bridgeID networkid.BridgeID,
	portal networkid.PortalKey,
	threadRoot networkid.MessageID,
	sender networkid.UserID,
) (exists bool, err error) {
	err = db.QueryRow(ctx, hasThreadMessageFromSenderQuery, bridgeID, portal.ID, portal.Receiver, threadRoot, sender).Scan(&exists)
	return
}
```

- [ ] **Step 2: Add `QuoteToMatrix`**

Insert into `pkg/msgconv/from-slack.go` after `slackTextToMatrix` (after line 302). It uses only imports the file already has (`cmp`, `context`, `html`, `strings`, `slack`, `bridgev2`, `event`):

```go

// QuoteToMatrix renders a Slack message for quoting it in another room. It returns the message's text as Matrix HTML
// (blocks and attachments are not rendered, and files are listed by name instead of being reuploaded), and the
// matrix.to URL of the bridged message, or "" if the message has no Matrix event.
func (mc *MessageConverter) QuoteToMatrix(ctx context.Context, source *bridgev2.UserLogin, channelID string, msg *slack.Msg) (quoteHTML, messageURL string) {
	ctx = context.WithValue(ctx, contextKeySource, source)
	var out strings.Builder
	if msg.Text != "" {
		out.WriteString(mc.mrkdwnToMatrixHtml(ctx, msg.Text, &event.Mentions{}))
	}
	for _, file := range msg.Files {
		if file.Mode == "tombstone" {
			continue
		}
		if out.Len() > 0 {
			out.WriteString("<br>")
		}
		out.WriteString("File: ")
		out.WriteString(html.EscapeString(cmp.Or(file.Name, file.Title, file.ID)))
	}
	return out.String(), mc.GetMentionedMessageURL(ctx, channelID, msg.Timestamp)
}
```

- [ ] **Step 3: Add the Activity portal key**

Append to `pkg/connector/id.go`:

```go

// makeActivityPortalKey returns the key of the login's Activity portal. It always has the login as receiver.
func (s *SlackClient) makeActivityPortalKey() networkid.PortalKey {
	return networkid.PortalKey{
		ID:       slackid.MakeActivityPortalID(s.TeamID, s.UserID),
		Receiver: s.UserLogin.ID,
	}
}
```

- [ ] **Step 4: Create `pkg/connector/activity_items.go`**

```go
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
		s.applyActivityMessageEvent(ctx, portal, evt)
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
			emoji = fmt.Sprintf(":%s:", item.Reaction)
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
```

- [ ] **Step 5: Return the Activity portal's info**

In `pkg/connector/chatinfo.go`, replace lines 450-459 (`GetChatInfo`) with:

```go
func (s *SlackClient) GetChatInfo(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
	if portal.ID == slackid.MakeActivityPortalID(s.TeamID, s.UserID) {
		return s.getActivityInfo(), nil
	}
	teamID, channelID := slackid.ParsePortalID(portal.ID)
	if teamID == "" {
		return nil, fmt.Errorf("invalid portal ID %q", portal.ID)
	} else if channelID == "" {
		return s.getTeamInfo(), nil
	} else {
		return s.fetchChatInfo(ctx, channelID, portal.MXID == "")
	}
}
```

- [ ] **Step 6: Ignore read receipts in the Activity room**

In `pkg/connector/handlematrix.go`, replace lines 371-376 with:

```go
func (s *SlackClient) HandleMatrixReadReceipt(ctx context.Context, msg *bridgev2.MatrixReadReceipt) error {
	if s.Client == nil {
		return bridgev2.ErrNotLoggedIn
	} else if !s.IsRealUser {
		return nil
	} else if msg.Portal.ID == slackid.MakeActivityPortalID(s.TeamID, s.UserID) {
		return nil
	}
```

- [ ] **Step 7: Hook message and reaction events**

In `pkg/connector/handleslack.go`, the current lines 345-353 are:

```go
		})
		wrapped = s.wrapMessage(meta, evt)

	case *slack.ReactionAddedEvent:
		meta, metaErr = s.makeEventMeta(ctx, evt.Item.Channel, nil, evt.User, evt.EventTimestamp)
		wrapped = s.wrapReaction(ctx, meta, evt.Reaction, true, evt.Item)
	case *slack.ReactionRemovedEvent:
		meta, metaErr = s.makeEventMeta(ctx, evt.Item.Channel, nil, evt.User, evt.EventTimestamp)
		wrapped = s.wrapReaction(ctx, meta, evt.Reaction, false, evt.Item)
```

Replace them with:

```go
		})
		meta.PostHandleFunc = s.activityMessagePostHandler(evt)
		wrapped = s.wrapMessage(meta, evt)

	case *slack.ReactionAddedEvent:
		meta, metaErr = s.makeEventMeta(ctx, evt.Item.Channel, nil, evt.User, evt.EventTimestamp)
		meta.PostHandleFunc = s.activityReactionPostHandler((*slack.ReactionEvent)(evt), true)
		wrapped = s.wrapReaction(ctx, meta, evt.Reaction, true, evt.Item)
	case *slack.ReactionRemovedEvent:
		meta, metaErr = s.makeEventMeta(ctx, evt.Item.Channel, nil, evt.User, evt.EventTimestamp)
		meta.PostHandleFunc = s.activityReactionPostHandler((*slack.ReactionEvent)(evt), false)
		wrapped = s.wrapReaction(ctx, meta, evt.Reaction, false, evt.Item)
```

- [ ] **Step 8: Record the backfill floor**

In `pkg/connector/handleslack.go`, the current lines 625-631 (inside `wrapChatResync`) are:

```go
		CheckNeedsBackfillFunc: func(ctx context.Context, latestBridgedMessage *database.Message) (bool, error) {
			if latestBridgedMessage == nil {
				return latestMessage != "" && latestMessage != "0000000000.000000", nil
			}
			_, _, latestBridgedID, _ := slackid.ParseMessageID(latestBridgedMessage.ID)
			return latestBridgedID < latestMessage, nil
		},
```

Replace them with:

```go
		CheckNeedsBackfillFunc: func(ctx context.Context, latestBridgedMessage *database.Message) (bool, error) {
			if latestBridgedMessage == nil {
				return latestMessage != "" && latestMessage != "0000000000.000000", nil
			}
			_, _, latestBridgedID, _ := slackid.ParseMessageID(latestBridgedMessage.ID)
			needsBackfill := latestBridgedID < latestMessage
			if needsBackfill && latestBridgedID != "" && s.Main.Config.ActivityRoom {
				// Messages that the forward backfill brings in after this one were missed while disconnected.
				s.activityFloors.set(meta.PortalKey, latestBridgedID)
			}
			return needsBackfill, nil
		},
```

- [ ] **Step 9: Queue items from the forward backfill**

In `pkg/connector/backfill.go`, replace lines 107-135 with:

```go
	convertedMessages := make([]*bridgev2.BackfillMessage, 0, len(chunk.Messages))
	var activityMessages []slack.Message
	var maxMsgID string
	for _, msg := range chunk.Messages {
		if threadTS != "" && msg.Timestamp == threadTS {
			continue
		} else if threadTS == "" && msg.ThreadTimestamp != "" && msg.ThreadTimestamp != msg.Timestamp {
			continue
		} else if getMessageEventType(&msg.Msg) != bridgev2.RemoteEventMessage && msg.ReplyCount == 0 {
			continue
		}
		convertedMessages = append(convertedMessages, s.wrapBackfillMessage(ctx, params.Portal, &msg.Msg, threadTS != ""))
		if params.Forward && s.Main.Config.ActivityRoom && s.activityFloors.isAfter(params.Portal.PortalKey, msg.Timestamp) {
			activityMessages = append(activityMessages, msg)
		}
		if maxMsgID < msg.Timestamp {
			maxMsgID = msg.Timestamp
		}
	}
	lastRead := s.getLastReadCache(channelID)
	resp := &bridgev2.FetchMessagesResponse{
		Messages: convertedMessages,
		Cursor:   networkid.PaginationCursor(chunk.ResponseMetadata.Cursor),
		HasMore:  chunk.HasMore,
		Forward:  params.Forward,
		MarkRead: lastRead != "" && maxMsgID != "" && lastRead >= maxMsgID,

		AggressiveDeduplication: threadTS != "",
	}
	if len(activityMessages) > 0 {
		// bridgev2 calls this after the batch was sent, so the originals are in the database and can be linked.
		resp.CompleteCallback = func() {
			s.queueActivityBackfill(ctx, params.Portal, channelID, activityMessages)
		}
	}
	if !resp.MarkRead && lastRead != "" && threadTS == "" {
		resp.ReadUpTo = slackid.ParseSlackTimestamp(lastRead)
	}
	return resp, nil
```

- [ ] **Step 10: Add the floors to `SlackClient`**

In `pkg/connector/client.go`, replace lines 159-162:

```go
	socketGap      socketModeGapTracker
	catchUpLock    sync.Mutex
	catchUpRunning bool
	catchUpPending bool
```

with:

```go
	socketGap      socketModeGapTracker
	catchUpLock    sync.Mutex
	catchUpRunning bool
	catchUpPending bool
	activityFloors activityFloors
```

- [ ] **Step 11: Document the option in the README**

In `README.md`, insert after line 33 (`up only if `backfill.enabled: true` is set in the bridge config.`):

```markdown

Set `activity_room: true` in the bridge config to get an *Activity* room under the workspace space. Like the
Activity panel of the Slack client, it collects mentions of you and your user groups, `@channel`/`@here`/`@everyone`,
reactions to your messages, and replies in threads you started or replied in. Each item links to the original
message. 1:1 DMs are left out, and Slack's thread subscriptions, keyword notifications and mute settings are not
reflected.
```

- [ ] **Step 12: Build, vet, test, format and lint**

Run: `go build -tags goolm ./... && go vet -tags goolm ./... && go test -tags goolm ./...`
Expected: no build or vet output; `ok` for `pkg/connector` and `pkg/slackid`; `pkg/msgconv` fails only with the known `TestSlackBlocksToMatrixMessageMention` panic.

Run: `go run golang.org/x/tools/cmd/goimports@latest -local go.mau.fi/mautrix-slack -l pkg`
Expected: no output.

Run: `go run honnef.co/go/tools/cmd/staticcheck@latest -tags goolm ./pkg/connector/... ./pkg/msgconv/... ./pkg/slackid/...`
Expected: no finding in the files this plan touches. Report any pre-existing findings elsewhere without fixing them.

- [ ] **Step 13: Commit**

```bash
git add pkg/connector/slackdb/thread.go pkg/msgconv/from-slack.go pkg/connector/activity_items.go pkg/connector/id.go pkg/connector/chatinfo.go pkg/connector/handlematrix.go pkg/connector/handleslack.go pkg/connector/backfill.go pkg/connector/client.go README.md
git commit --no-gpg-sign -m "connector: post mentions, reactions and thread replies to an Activity room"
```

---

### Task 3: Manual verification (needs the human)

This task needs a personal Slack test workspace with a second account, the dev bridge, and a Matrix login. The parent session runs it with the user; subagents do not.

- [ ] **Step 1: Run a dev bridge from the branch** with `activity_room: true` and `backfill.enabled: true`, and log in with `login app` using an app installed from `app-manifest-user.yaml` in the test workspace.

- [ ] **Step 2: Items.** From the second account, post: a mention of the user; a mention of a user group the user belongs to; `@here`; a reaction to one of the user's messages; a reply in a thread the user started; a reply in a thread the user replied in (from Matrix or Slack). Expected: each produces one item in the Activity room under the workspace space, sent by the second account's ghost, with the channel link, the reason, the quote and a working `View message` link. A message in a 1:1 DM produces no item.

- [ ] **Step 3: Lifecycle.** From the second account: edit a message to add a mention (new item); edit its wording (item edited); edit the mention away (item redacted); delete a mentioning message (item redacted); remove the reaction (item redacted). Edit a mentioning message so that Slack only adds a link preview (no item edit).

- [ ] **Step 4: Catch-up.** Stop the bridge for more than 1 minute. Meanwhile, from the second account, post a mention and a reply in the user's thread. Start the bridge. Expected: both items appear. Create a new channel with older messages that mention the user and let the bridge create its portal: no items from its initial backfill.

- [ ] **Step 5: Matrix side.** Sending a message in the Activity room returns an error notice and nothing reaches Slack. Reading the room produces no errors in the log.
