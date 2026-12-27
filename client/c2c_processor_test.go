package client

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Ovler-Young/MiraiGo/client/internal/network"
	"github.com/Ovler-Young/MiraiGo/client/pb/msg"
	"github.com/Ovler-Young/MiraiGo/internal/proto"
	"github.com/Ovler-Young/MiraiGo/message"
)

func TestLoginAnswer(t *testing.T) {
	const self, friend, now = voiceTestSelf, voiceTestSender, 1700000000
	entry := func(typ, cmd int32, from, to int64, seq, time int32) *msg.Message {
		return &msg.Message{
			Head: &msg.MessageHead{
				FromUin: proto.Some(from), ToUin: proto.Some(to), MsgType: proto.Some(typ), C2CCmd: proto.Some(cmd),
				MsgSeq: proto.Some(seq), MsgTime: proto.Some(time), MsgUid: proto.Some(int64(seq)),
				C2CTmpMsgHead: &msg.C2CTempMessageHead{GroupCode: proto.Some(int64(voiceTestGroup))},
			},
			Body: &msg.MessageBody{
				RichText: &msg.RichText{
					Attr:  &msg.Attr{Random: proto.Some(seq * 10)},
					Elems: []*msg.Elem{{Text: &msg.Text{Str: proto.Some("text")}}},
				},
				MsgContent: make([]byte, 8),
			},
		}
	}
	voice := entry(208, 0, friend, self, 4, now)
	voice.Body.RichText.Ptt = &msg.Ptt{FileName: proto.Some("voice.amr")}
	received := func(messages ...*msg.Message) (offline []OfflinePrivateMessage, live []int32) {
		c, answers := voiceTestClient(t)
		answers <- nil // only the request to delete the messages is answered
		c.OfflinePrivateMessageEvent.Subscribe(func(_ *QQClient, m *OfflinePrivateMessage) {
			m.Parse = nil
			offline = append(offline, *m)
		})
		c.PrivateMessageEvent.Subscribe(func(_ *QQClient, m *message.PrivateMessage) { live = append(live, m.Id) })
		c.SelfPrivateMessageEvent.Subscribe(func(_ *QQClient, m *message.PrivateMessage) { live = append(live, m.Id) })
		c.TempMessageEvent.Subscribe(func(_ *QQClient, m *TempMessageEvent) { live = append(live, m.Message.Id) })
		answer, err := proto.Marshal(&msg.GetMessageResponse{
			SyncFlag:    proto.Some(msg.SyncFlag_STOP),
			UinPairMsgs: []*msg.UinPairMessage{{LastReadTime: proto.Some(int32(now - 1)), Messages: messages}},
		})
		require.NoError(t, err)
		_, err = decodeMessageSvcPacket(c, &network.Packet{Payload: answer, Params: network.RequestParams{"init": true}})
		require.NoError(t, err)

		c.commMsgProcessor(messages[0], nil) // pushed as well
		c.commMsgProcessor(entry(166, 11, friend, self, 99, now), nil)
		return offline, live
	}

	offline, live := received(
		entry(166, 11, friend, self, 1, now),
		entry(166, 11, friend, self, 2, now-3600), // read on another device
		entry(166, 11, self, friend, 3, now),      // sent from another device
		voice,
	)
	assert.Equal(t, []OfflinePrivateMessage{
		{Sender: friend, Target: self, Id: 1, InternalId: 10, Time: now},
		{Sender: friend, Target: self, Id: 2, InternalId: 20, Time: now - 3600},
		{Sender: self, Target: friend, Id: 3, InternalId: 30, Time: now},
		{Sender: friend, Target: self, Id: 4, InternalId: 40, Time: now},
	}, offline)
	assert.Equal(t, []int32{99}, live)

	offline, live = received(
		entry(33, 0, friend, self, 1, now),  // member joined a group
		entry(84, 0, friend, self, 2, now),  // group request
		entry(187, 0, friend, self, 3, now), // friend request
		entry(529, 4, friend, self, 4, now), // file
		entry(141, 11, friend, self, 5, now),
	)
	assert.Empty(t, offline)
	assert.Equal(t, []int32{99}, live)
}
