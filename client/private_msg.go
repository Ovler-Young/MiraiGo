package client

import (
	"math/rand"
	"time"

	"github.com/pkg/errors"

	"github.com/Ovler-Young/MiraiGo/client/pb/msg"
	"github.com/Ovler-Young/MiraiGo/internal/proto"
	"github.com/Ovler-Young/MiraiGo/message"
)

func (c *QQClient) SendPrivateMessage(target int64, m *message.SendingMessage) *message.PrivateMessage {
	mr := int32(rand.Uint32())
	var seq int32
	t := time.Now().Unix()
	imgCount := 0
	frag := true
	for _, e := range m.Elements {
		switch e.Type() {
		case message.Image:
			imgCount++
		case message.Reply:
			frag = false
		}
	}
	msgLen := message.EstimateLength(m.Elements)
	if msgLen > message.MaxMessageSize || imgCount > 50 {
		return nil
	}
	if frag && (msgLen > 300 || imgCount > 2) && target == c.Uin {
		div := int32(rand.Uint32())
		fragmented := m.ToFragmented()
		for i, elems := range fragmented {
			fseq := c.nextFriendSeq()
			if i == 0 {
				seq = fseq
			}
			_, pkt := c.buildFriendSendingPacket(target, fseq, mr, int32(len(fragmented)), int32(i), div, t, elems)
			_ = c.sendPacket(pkt)
		}
	} else {
		seq = c.nextFriendSeq()
		if target != c.Uin {
			_, pkt := c.buildFriendSendingPacket(target, seq, mr, 1, 0, 0, t, m.Elements)
			_ = c.sendPacket(pkt)
		}
	}
	c.stat.MessageSent.Add(1)
	ret := &message.PrivateMessage{
		Id:         seq,
		InternalId: mr,
		Self:       c.Uin,
		Target:     target,
		Time:       int32(t),
		Sender: &message.Sender{
			Uin:      c.Uin,
			Nickname: c.Nickname,
			IsFriend: true,
		},
		Elements: m.Elements,
	}
	go c.SelfPrivateMessageEvent.dispatch(c, ret)
	return ret
}

// SendGroupTempMessage sends m to a member of a group as a temporary session.
// It returns once QQ has accepted the message.
func (c *QQClient) SendGroupTempMessage(groupCode, target int64, m *message.SendingMessage) (*message.TempMessage, error) {
	group := c.FindGroup(groupCode)
	if group == nil {
		return nil, errors.Errorf("group %v not found", groupCode)
	}
	if c.FindFriend(target) != nil {
		pm := c.SendPrivateMessage(target, m)
		if pm == nil {
			return nil, errors.New("message too long")
		}
		return &message.TempMessage{
			Id:         pm.Id,
			InternalId: pm.InternalId,
			Time:       pm.Time,
			GroupCode:  group.Code,
			GroupName:  group.Name,
			Self:       c.Uin,
			Sender:     pm.Sender,
			Elements:   m.Elements,
		}, nil
	}
	mr := int32(rand.Uint32())
	seq := c.nextFriendSeq()
	t := time.Now().Unix()
	if err := c.sendTempPacket(c.buildGroupTempSendingPacket(group.Uin, target, seq, mr, t, m)); err != nil {
		return nil, err
	}
	ret := c.sentTempMessage(seq, mr, t, m)
	ret.GroupCode, ret.GroupName = group.Code, group.Name
	return ret, nil
}

func (c *QQClient) sendWPATempMessage(target int64, sig []byte, m *message.SendingMessage) (*message.TempMessage, error) {
	mr := int32(rand.Uint32())
	seq := c.nextFriendSeq()
	t := time.Now().Unix()
	if err := c.sendTempPacket(c.buildWPATempSendingPacket(target, sig, seq, mr, t, m)); err != nil {
		return nil, err
	}
	return c.sentTempMessage(seq, mr, t, m), nil
}

// sendTempPacket sends a message of a temporary session once and reads QQ's answer.
func (c *QQClient) sendTempPacket(seq uint16, pkt []byte) error {
	payload, err := c.sendAndWaitDynamic(seq, pkt)
	if err != nil {
		return errors.Wrap(err, "no answer from QQ")
	}
	rsp := msg.SendMessageResponse{}
	if err := proto.Unmarshal(payload, &rsp); err != nil {
		return errors.Wrap(err, "failed to unmarshal protobuf message")
	}
	if rsp.Result.Unwrap() != 0 {
		return errors.Errorf("QQ refused the message: %v %v", rsp.Result.Unwrap(), rsp.ErrMsg.Unwrap())
	}
	c.stat.MessageSent.Add(1)
	return nil
}

func (c *QQClient) sentTempMessage(seq, random int32, t int64, m *message.SendingMessage) *message.TempMessage {
	return &message.TempMessage{
		Id:         seq,
		InternalId: random,
		Time:       int32(t),
		Self:       c.Uin,
		Sender: &message.Sender{
			Uin:      c.Uin,
			Nickname: c.Nickname,
			IsFriend: true,
		},
		Elements: m.Elements,
	}
}

func (s *TempSessionInfo) SendMessage(m *message.SendingMessage) (*message.TempMessage, error) {
	switch s.Source {
	case GroupSource:
		return s.client.SendGroupTempMessage(s.GroupCode, s.Sender, m)
	case ConsultingSource:
		return s.client.sendWPATempMessage(s.Sender, s.sig, m)
	default:
		return nil, errors.New("unsupported message source")
	}
}

/* this function is unused
func (c *QQClient) buildGetOneDayRoamMsgRequest(target, lastMsgTime, random int64, count uint32) (uint16, []byte) {
	seq := c.nextSeq()
	req := &msg.PbGetOneDayRoamMsgReq{
		PeerUin:     proto.Uint64(uint64(target)),
		LastMsgTime: proto.Uint64(uint64(lastMsgTime)),
		Random:      proto.Uint64(uint64(random)),
		ReadCnt:     proto.Some(count),
	}
	payload, _ := proto.Marshal(req)
	packet := packets.BuildUniPacket(c.Uin, seq, "MessageSvc.PbGetOneDayRoamMsg", 1, c.SessionId, EmptyBytes, c.sigInfo.d2Key, payload)
	return seq, packet
}
*/

// splitPrivateVoice takes a voice out of the elements: it is sent beside them.
func splitPrivateVoice(m []message.IMessageElement) ([]message.IMessageElement, *msg.Ptt) {
	if len(m) > 0 {
		if p, ok := m[0].(*message.PrivateVoiceElement); ok {
			return []message.IMessageElement{}, p.Ptt
		}
	}
	return m, nil
}

// MessageSvc.PbSendMsg
func (c *QQClient) buildFriendSendingPacket(target int64, msgSeq, r, pkgNum, pkgIndex, pkgDiv int32, time int64, m []message.IMessageElement) (uint16, []byte) {
	m, ptt := splitPrivateVoice(m)
	req := &msg.SendMessageRequest{
		RoutingHead: &msg.RoutingHead{C2C: &msg.C2C{ToUin: proto.Some(target)}},
		ContentHead: &msg.ContentHead{PkgNum: proto.Some(pkgNum), PkgIndex: proto.Some(pkgIndex), DivSeq: proto.Some(pkgDiv)},
		MsgBody: &msg.MessageBody{
			RichText: &msg.RichText{
				Elems: message.ToProtoElems(m, false),
				Ptt:   ptt,
			},
		},
		MsgSeq:     proto.Some(msgSeq),
		MsgRand:    proto.Some(r),
		SyncCookie: syncCookie(time),
	}
	payload, _ := proto.Marshal(req)
	return c.uniPacket("MessageSvc.PbSendMsg", payload)
}

// MessageSvc.PbSendMsg
func (c *QQClient) buildGroupTempSendingPacket(groupUin, target int64, msgSeq, r int32, time int64, m *message.SendingMessage) (uint16, []byte) {
	elems, ptt := splitPrivateVoice(m.Elements)
	req := &msg.SendMessageRequest{
		RoutingHead: &msg.RoutingHead{GrpTmp: &msg.GrpTmp{
			GroupUin: proto.Some(groupUin),
			ToUin:    proto.Some(target),
		}},
		ContentHead: &msg.ContentHead{PkgNum: proto.Int32(1)},
		MsgBody: &msg.MessageBody{
			RichText: &msg.RichText{
				Elems: message.ToProtoElems(elems, false),
				Ptt:   ptt,
			},
		},
		MsgSeq:     proto.Some(msgSeq),
		MsgRand:    proto.Some(r),
		SyncCookie: syncCookie(time),
	}
	payload, _ := proto.Marshal(req)
	return c.uniPacket("MessageSvc.PbSendMsg", payload)
}

func (c *QQClient) buildWPATempSendingPacket(uin int64, sig []byte, msgSeq, r int32, time int64, m *message.SendingMessage) (uint16, []byte) {
	elems, ptt := splitPrivateVoice(m.Elements)
	req := &msg.SendMessageRequest{
		RoutingHead: &msg.RoutingHead{WpaTmp: &msg.WPATmp{
			ToUin: proto.Uint64(uint64(uin)),
			Sig:   sig,
		}},
		ContentHead: &msg.ContentHead{PkgNum: proto.Int32(1)},
		MsgBody: &msg.MessageBody{
			RichText: &msg.RichText{
				Elems: message.ToProtoElems(elems, false),
				Ptt:   ptt,
			},
		},
		MsgSeq:     proto.Some(msgSeq),
		MsgRand:    proto.Some(r),
		SyncCookie: syncCookie(time),
	}
	payload, _ := proto.Marshal(req)
	return c.uniPacket("MessageSvc.PbSendMsg", payload)
}

func syncCookie(time int64) []byte {
	cookie, _ := proto.Marshal(&msg.SyncCookie{
		Time:   proto.Some(time),
		Ran1:   proto.Int64(rand.Int63()),
		Ran2:   proto.Int64(rand.Int63()),
		Const1: proto.Some(syncConst1),
		Const2: proto.Some(syncConst2),
		Const3: proto.Int64(0x1d),
	})
	return cookie
}
