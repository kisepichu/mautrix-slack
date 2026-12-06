# Activity room — design

- Date: 2026-12-06
- Base: branch `user-token`

## Summary

Add an optional **Activity room** per login: one Matrix room that collects what the Slack client's Activity panel
shows, so that mentions, reactions to the user's messages and replies in the user's threads can be followed from one
place. Each item is posted by the ghost of the person who caused it and links to the original Matrix event.

## Background

- The bridge ignores the RTM `desktop_notification` event (`pkg/connector/handleslack.go`).
- `<@user>`, `<!subteam^…>`, `<!channel>`, `<!here>` and `<!everyone>` are converted to `m.mentions`
  (`pkg/msgconv/mrkdwn/tag.go`), so each portal highlights its own mentions. Nothing collects them across rooms.
- The Slack client fills its Activity panel from the undocumented `activity.feed` method. Third-party clients call it
  with browser session tokens (`xoxc-`). It is unlikely to accept a user token (`xoxp-`); this was not tested.
- An app login (`xoxp-` + Socket Mode) receives `message`, `reaction_added` and `reaction_removed` events. A thread
  reply carries `thread_ts` and `parent_user_id`. That is enough to build an approximation of the Activity panel
  from events.

## Goals

- With `activity_room: true`, an app login gets an Activity room under the workspace space. It receives an item for:
  - a message that mentions the user (`<@user>`),
  - a message that mentions a user group the user belongs to (`<!subteam^…>`),
  - a message with `<!channel>`, `<!here>` or `<!everyone>`,
  - a reaction by someone else to the user's message,
  - a reply in a thread that the user started or replied in.
- Items follow the original: edits update them, deletions and removed reactions redact them.
- Messages that the app-login catch-up brings in after a disconnection also produce items.

## Non-goals

- Using `activity.feed` or `desktop_notification`.
- Slack's thread subscriptions, keyword notifications, mute settings and Activity read state.
- 1:1 DMs. Their portals already notify for every message.
- Grouping several reactions into one item.
- Testing with browser-session logins. The same code runs for them, but only app logins are verified.

## Design

### 1. Configuration (`pkg/connector/config.go`, `example-config.yaml`)

- New option `activity_room` (bool, default `false`), copied in `upgradeConfig` and documented in
  `example-config.yaml`. Off by default so that upstream users see no change.
- `README.md`: a short paragraph on the option, in the user-token login section.

### 2. Activity portal

- Portal ID: `activity-<teamID>-<userID>` (`slackid.MakeActivityPortalID`). The receiver is always the login ID,
  regardless of `split_portals`, because the room belongs to one login.
- `ParsePortalID` returns `("", "")` for this ID because it has three dash-separated parts. Existing code that needs a
  channel ID already skips or rejects such portals: the app-login catch-up loop, `queueCatchUpResync`,
  `FetchMessages`, and the Matrix handlers in `handlematrix.go`.
- The portal is created by the first item: every item event sets `CreatePortal: true`. Users with no activity get no
  room.
- `GetChatInfo` gets one branch before the existing ID check. For the login's Activity portal ID it returns:
  - name `Activity`,
  - parent: the team portal,
  - room type: default (group),
  - members: only the user. Ghosts join when they post items.
  - `CanBackfill: false`.
  `mute_channels_by_default` does not apply.

### 3. Classification (`pkg/connector/activity.go`)

Pure functions that make no Slack API calls, so that they can be table-tested.

```go
type activityReason int

const (
	activityNone        activityReason = iota
	activityMention                    // <@self>
	activityUserGroup                  // <!subteam^…> with self as a member
	activityBroadcast                  // <!channel>, <!here>, <!everyone>
	activityThreadReply                // reply in a thread the user started or replied in
)

type activityMatch struct {
	Reason activityReason
	// Target is the user group ID for activityUserGroup, and "channel", "here" or "everyone" for activityBroadcast.
	Target string
}

// classifyMessage decides whether a message produces an Activity item.
// inUserGroup reports whether self is a member of a user group.
// repliedInThread reports whether the bridge has a message from self in the thread with the given parent ts.
func classifyMessage(
	channelID string,
	msg *slack.Msg,
	selfID string,
	inUserGroup func(userGroupID string) bool,
	repliedInThread func(threadTS string) bool,
) activityMatch
```

Rules:

- Excluded: messages whose `user` is self (this includes messages that the user's app posted for them), 1:1 DMs
  (channel ID starts with `D`), and messages for which `getMessageEventType` is not `RemoteEventMessage`.
- Mentions are read from the tokens in `text` (`<@U…>`, `<!subteam^S…>`, `<!channel>`, `<!here>`, `<!everyone>`,
  each with an optional `|label`).
- One item per message. When several reasons apply, the first in this order wins: mention, user group, broadcast,
  thread reply. A mention inside a thread counts as a mention.
- User group membership comes from the existing user group cache (`GetUserGroupInfoForMention`).
- A thread reply is a message with `thread_ts` different from `ts`, including "also send to channel". It qualifies if
  `parent_user_id` is self, or if `repliedInThread` returns true. `repliedInThread` is a query in `slackdb` against
  bridgev2's `message` table (`thread_root_id` = parent message ID, `sender_id` = self's ghost ID, same portal).
  Messages sent from Matrix are stored with self's ghost ID too (`handlematrix.go`).

```go
// isActivityReaction reports whether a reaction produces an Activity item: a message reaction by someone else to a
// message by self, outside 1:1 DMs.
func isActivityReaction(item slack.ReactionItem, itemUser, reactor, selfID string) bool
```

### 4. Item lifecycle

Item IDs (built, never parsed; `ParseMessageID` rejects them because they do not have three parts):

- message items: `activity-msg-<original message ID>`
- reaction items: `activity-reaction-<original message ID>-<reactor user ID>-<emoji name>`

| Original event | Activity event |
|---|---|
| new message that qualifies | message |
| `reaction_added` that qualifies | message |
| `reaction_removed` | remove of that reaction item |
| `message_deleted`, or a tombstone `message_changed` | remove of the message item, and of the reaction items built from `previous_message.reactions` |
| `message_changed` | see `planActivityEdit` |

```go
type activityEditAction int

const (
	activityEditNone   activityEditAction = iota
	activityEditCreate                    // upsert: create, or edit if it exists
	activityEditUpdate                    // edit; ignored if the item does not exist
	activityEditRemove                    // remove; ignored if the item does not exist
)

// planActivityEdit decides what an edit of the original does to its item. prev is nil when the event has no
// previous_message.
func planActivityEdit(prev *activityMatch, next activityMatch) activityEditAction
```

`next` is `classifyMessage` of the event's `message` (the new content), `prev` of its `previous_message`.

- `next` qualifies, `prev` known and not qualifying: create (a mention was added by the edit).
- `next` qualifies, `prev` qualifying or unknown: update. An unknown previous content never creates an item, so
  editing an old message does not add an item for it.
- `next` does not qualify, `prev` qualifying or unknown: remove.
- Neither qualifies: nothing.
- An update whose `text` is the same in `previous_message` and `message` (for example, when Slack adds a link
  preview) changes nothing, because the item only quotes `text`.

Create uses `RemoteEventMessageUpsert`; its `HandleExisting` returns the edit as a sub-event. Removes and edits of
missing items are ignored by bridgev2.

### 5. Item content

- Sender: the ghost of the message author, or of the reactor for reaction items. A per-message username
  (`msg.Username`) is copied as for normal messages.
- `m.text`, HTML:
  1. A header: the channel portal's name linked to its room (`matrix.to`), then the reason: `mentioned you`,
     `mentioned @<group handle>`, `@channel` / `@here` / `@everyone`, `replied to a thread`, or
     `reacted <emoji> to your message`. Unicode emoji are shown as they are; custom emoji are shown as an inline
     `data-mx-emoticon` image, like custom emoji in bridged message bodies, with `:<name>:` as the text fallback.
  2. A blockquote of the original message: `text` rendered from mrkdwn by a new exported msgconv method. Blocks are
     not rendered and files are not re-uploaded; file names are listed.
  3. `View message`, linked to the original Matrix event with the existing `GetMentionedMessageURL`. Omitted if the
     original has no Matrix event.
- `m.mentions` is empty. Items do not highlight; whether they notify follows the Activity room's notification
  setting. This avoids a second highlight for a mention that the channel portal already highlights.
- Reaction items quote the user's message, fetched once from Slack: `conversations.replies` if the bridged message
  has a thread root, otherwise `conversations.history`, both with `latest` = `oldest` = ts and `inclusive`. If the
  fetch fails, the item has no quote.
- Item timestamp and stream order: the original message ts, or the reaction's `event_ts`.

### 6. Where items are produced

Only when `activity_room` is on, and only for events that the bridge bridges (with `dm_only`, channel events are not
bridged and produce no items).

- **Live events and the thread-reply catch-up.** `wrapEvent` sets `EventMeta.PostHandleFunc` on `MessageEvent`,
  `ReactionAddedEvent` and `ReactionRemovedEvent`. bridgev2 calls it after the channel portal handled the event, so
  the original is in the database and its link can be built. It classifies and queues the Activity events with
  `QueueRemoteEvent`. The thread catch-up dispatches replies through `HandleSlackEvent`, so it takes the same path.
  When the channel portal drops a duplicate, the Activity portal drops the item too, because the item ID is the same.
- **Top-level catch-up (forward backfill).**
  - `wrapChatResync`'s `CheckNeedsBackfillFunc` records a floor for the portal when it returns true with a non-nil
    latest bridged message: the ts of that message. Floors are kept in memory per login.
  - `FetchMessages` with `Forward` (main timeline or thread) keeps the returned messages newer than the portal's
    floor as pending, and the response's `CompleteCallback`, which bridgev2 calls after the batch was sent, queues
    the items of everything pending for the portal. With batch sending (Beeper), bridgev2 fetches the replies of
    backfilled threads while it builds the main batch and never calls their callbacks; the main timeline's callback
    runs after the whole batch, threads included, was sent, and queues those replies too. Without batch sending,
    thread backfills run after the main callback and each thread's callback queues its own replies.
  - Initial backfill of a new portal records no floor, and backward backfill only returns messages older than the
    portal's oldest message, so neither produces items.
- Timestamps are compared as numbers (`slackid.ParseSlackTimestamp`), as in the catch-up.

### 7. Matrix side

- Messages, edits, reactions, redactions, membership, name and topic changes in the Activity room are not sent to
  Slack. The existing `ParsePortalID` / `ParseMessageID` checks return errors for them.
- `HandleMatrixReadReceipt` returns nil for the Activity portal, so that reading it does not log errors for
  browser-session logins.

## Error handling

- A failure while classifying or building an item (user group lookup, database query, fetching the quoted message)
  is logged at warn level with the original message ID. That item is skipped or built without the failing part; the
  channel portal is not affected.
- `PostHandleFunc` also runs when the channel portal failed to handle the event. The item is then built without a
  link.
- Portal creation failures are logged by bridgev2.

## Testing

### Automated

- `classifyMessage` table tests:
  - each reason, and the order when several apply,
  - exclusions: own message, 1:1 DM, non-message subtypes,
  - user group mention with and without self as a member,
  - thread reply via `parent_user_id`, via `repliedInThread`, and neither,
  - mention tokens with labels.
- `isActivityReaction`: own message reacted by someone else, own reaction, someone else's message, non-message item,
  1:1 DM.
- `planActivityEdit`: every combination of known/unknown `prev` and qualifying/non-qualifying `next`.
- The floor check: numeric ts comparison, and no items for a portal without a floor.
- `go test ./...` passes, including upstream's tests.

### Manual (personal test workspace)

Run the bridge with `activity_room: true` and an app login from `app-manifest-user.yaml`. A second account in the
test workspace mentions and reacts. Check:

1. A mention, a user group mention, `@here`, a reaction to the user's message, a reply in the user's thread and a
   reply in a thread the user replied in each produce an item from the other account's ghost. `View message` opens
   the original event.
2. Editing a message to add a mention creates an item; editing its wording updates the item; removing the mention
   redacts it. Deleting the original and removing the reaction redact their items.
3. With the bridge stopped for more than 1 minute, a mention and a thread reply produce items after it starts.
   Creating a new portal with initial backfill produces no items.

## Known limitations

- Slack thread subscriptions, keyword notifications, mute settings and Activity read state are not reflected.
- Mentions that appear only in blocks or attachments are not detected.
- "Threads the user replied in" only knows replies that the bridge has stored. Threads where the user was only
  mentioned are not followed.
- Reactions, edits and deletions missed while disconnected are not caught up, as with the existing catch-up.
- Each reaction is a separate item.

## Upstreaming

The feature is off by default and self-contained: one option, one portal kind, `activity.go`, one exported msgconv
method, one `slackdb` query, and hooks in `wrapEvent`, `wrapChatResync`, `FetchMessages` and `GetChatInfo`.
