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
