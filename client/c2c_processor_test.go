package client

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	// received returns the events of an answer that comes during a login, and of
	// two messages that are pushed after it.
	received := func(params network.RequestParams, messages ...*msg.Message) (offline []OfflinePrivateMessage, live []int32) {
		c, _ := voiceTestClient(t)
		requests := func(want int) {
			require.Eventually(t, func() bool {
				n := 0
				c.handlers.Range(func(uint16, *handlerInfo) bool { n++; return true })
				return n == want
			}, 5*time.Second, time.Millisecond)
		}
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
		done := make(chan error, 2)
		go func() { done <- c.init(false) }()
		requests(1) // the registration
		go func() {
			_, err := decodeMessageSvcPacket(c, &network.Packet{Payload: answer, Params: params})
			done <- err
		}()
		requests(2) // and the one to delete the messages
		c.handlers.Range(func(_ uint16, h *handlerInfo) bool { h.fun([]byte(nil), errors.New("refused")); return true })
		<-done
		<-done
		assert.EqualValues(t, 2, c.stat.PacketSent.Load(), "no other request")

		c.commMsgProcessor(messages[0], nil) // pushed as well
		c.commMsgProcessor(entry(166, 11, friend, self, 99, int32(time.Now().Unix())), nil)
		return offline, live
	}

	login := network.RequestParams{"init": true}
	for _, params := range []network.RequestParams{login, nil} { // nil: the answer to another request
		offline, live := received(params,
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
	}

	offline, live := received(login,
		entry(33, 0, friend, self, 1, now),  // member joined a group
		entry(84, 0, friend, self, 2, now),  // group request
		entry(187, 0, friend, self, 3, now), // friend request
		entry(529, 4, friend, self, 4, now), // file
	)
	assert.Empty(t, offline)
	assert.Equal(t, []int32{99}, live)

	// temporary sessions are reported however long they waited, and before the group list is there
	for _, params := range []network.RequestParams{login, nil} {
		offline, live = received(params,
			entry(141, 11, friend, self, 5, now),
			entry(141, 11, friend, self, 6, now-3600),
			entry(141, 11, self, friend, 7, now), // sent from another device
		)
		assert.Equal(t, []int32{5, 6, 99}, live)
		assert.Equal(t, []OfflinePrivateMessage{{Sender: self, Target: friend, Id: 7, InternalId: 70, Time: now}}, offline)
	}

	// one sent from another device while the client runs
	c, _ := voiceTestClient(t)
	var own []message.PrivateMessage
	c.SelfPrivateMessageEvent.Subscribe(func(_ *QQClient, m *message.PrivateMessage) { own = append(own, *m) })
	for i, head := range []bool{true, false} {
		m := entry(141, 11, self, friend, int32(30000+i), int32(time.Now().Unix()))
		if !head {
			m.Head.C2CTmpMsgHead = nil
		}
		c.commMsgProcessor(m, nil)
	}
	require.Len(t, own, 2)
	assert.EqualValues(t, friend, own[0].Target)
	assert.EqualValues(t, self, own[0].Sender.Uin)
	assert.EqualValues(t, 30001, c.friendSeq.Load(), "the next own message does not use the number again")
}

func TestMessageInTwoAnswersAtOnce(t *testing.T) {
	c := NewClientEmpty()
	var got atomic.Int32
	c.PrivateMessageEvent.Subscribe(func(*QQClient, *message.PrivateMessage) { got.Add(1) })
	const messages = 500
	for i := int32(1); i <= messages; i++ {
		m := &msg.Message{
			Head: &msg.MessageHead{FromUin: proto.Some(int64(voiceTestSender)), MsgType: proto.Some(int32(166)), C2CCmd: proto.Some(int32(11)), MsgSeq: proto.Some(i)},
			Body: &msg.MessageBody{RichText: &msg.RichText{Elems: []*msg.Elem{{}}}},
		}
		var answers sync.WaitGroup
		start := make(chan struct{})
		for n := 0; n < 4; n++ {
			answers.Add(1)
			go func() {
				defer answers.Done()
				<-start
				c.commMsgProcessor(m, nil)
			}()
		}
		close(start)
		answers.Wait()
	}
	assert.EqualValues(t, messages, got.Load())
}
