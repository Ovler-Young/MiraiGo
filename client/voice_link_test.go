package client

import (
	"encoding/hex"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Ovler-Young/MiraiGo/client/pb/msg"
	"github.com/Ovler-Young/MiraiGo/internal/proto"
	"github.com/Ovler-Young/MiraiGo/message"
)

const (
	voiceTestSelf   = 10001
	voiceTestSender = 10002
	voiceTestGroup  = 123456789
)

func voiceTestMessage(downPara string) *msg.Message {
	return &msg.Message{
		Head: &msg.MessageHead{
			FromUin:   proto.Some(int64(voiceTestSender)),
			ToUin:     proto.Some(int64(voiceTestSelf)),
			GroupInfo: &msg.GroupInfo{GroupCode: proto.Some(int64(voiceTestGroup))},
		},
		Body: &msg.MessageBody{RichText: &msg.RichText{Ptt: &msg.Ptt{
			FileUuid:     []byte("/file-uuid"),
			FileMd5:      []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
			FileName:     proto.Some("voice.amr"),
			FileId:       proto.Some(int32(1234567890)),
			FileKey:      []byte("other-key"),
			GroupFileKey: []byte("group-file-key"),
			DownPara:     []byte(downPara),
			Format:       proto.Some(int32(1)),
		}}},
	}
}

// voiceTestClient 返回已连接的客户端, 每个请求依次以 answers 中的数据回复
func voiceTestClient(t *testing.T) (c *QQClient, answers chan []byte) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	c = NewClientEmpty()
	c.UseDevice(GenRandomDevice())
	c.Uin = voiceTestSelf
	c.GroupList = []*GroupInfo{{Code: voiceTestGroup, client: c, Members: []*GroupMemberInfo{{Uin: voiceTestSender}}}}
	require.NoError(t, c.TCP.Connect(l.Addr().String()))
	t.Cleanup(c.TCP.Close)
	conn, err := l.Accept()
	require.NoError(t, err)
	answers = make(chan []byte, 1)
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
			answer := <-answers
			c.handlers.Range(func(seq uint16, h *handlerInfo) bool {
				c.handlers.Delete(seq)
				h.fun(answer, nil)
				return true
			})
		}
	}()
	return c, answers
}

func voiceTestURL(t *testing.T, elems []message.IMessageElement) string {
	require.Len(t, elems, 1)
	voice := elems[0].(*message.VoiceElement)
	assert.Equal(t, "voice.amr", voice.Name)
	return voice.Url
}

// 期望值按 mirai Cmd0x388 与 Cmd0x346 的字段编号独立编码
func TestVoiceLinkReq(t *testing.T) {
	m := voiceTestMessage("")
	assert.Equal(t, "08031004324108959aef3a10914e2210000102030405060708090a0b0c0d0e0f28053009380040034a05382e352e3550d285d8cc045a0e67726f75702d66696c652d6b65796001",
		hex.EncodeToString(buildGroupVoiceLinkReq(m)))
	assert.Equal(t, "08b009721350924ea2010a2f66696c652d75756964a81f01a80611b00668",
		hex.EncodeToString(buildPrivateVoiceLinkReq(voiceTestSender, m.Body.RichText.Ptt.FileUuid)))
}

func TestGroupVoiceLink(t *testing.T) {
	c, answers := voiceTestClient(t)
	entry := func(e proto.DynamicMessage) []byte { return proto.DynamicMessage{6: e}.Encode() }
	for name, x := range map[string]struct {
		answer []byte
		link   string
	}{
		"domain":      {entry(proto.DynamicMessage{8: "old.example", 9: "/?K", 28: "voice.example"}), "http://voice.example/?K"},
		"down domain": {entry(proto.DynamicMessage{8: "old.example", 9: "/?K"}), "http://old.example/?K"},
		"error code":  {entry(proto.DynamicMessage{3: uint32(7), 4: "gone", 9: "/?K", 28: "voice.example"}), ""},
		"no entry":    {[]byte{}, ""},
		"no host":     {entry(proto.DynamicMessage{9: "/?K"}), ""},
		"no path":     {entry(proto.DynamicMessage{28: "voice.example"}), ""},
		"broken":      {[]byte{0x32, 0x7f}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			answers <- x.answer
			m := c.parseGroupMessage(voiceTestMessage(""))
			assert.Equal(t, x.link, voiceTestURL(t, m.Elements))
		})
	}
}

func TestPrivateVoiceLink(t *testing.T) {
	c, answers := voiceTestClient(t)
	entry := func(e proto.DynamicMessage) []byte { return proto.DynamicMessage{14: e}.Encode() }
	link := func(d proto.DynamicMessage) []byte {
		return entry(proto.DynamicMessage{20: "success", 30: d})
	}
	for name, x := range map[string]struct {
		answer []byte
		link   string
	}{
		"full link":  {link(proto.DynamicMessage{30: "x.example", 50: "https://voice.example/?K"}), "https://voice.example/?K"},
		"path":       {link(proto.DynamicMessage{30: "voice.example", 50: "/?K"}), "http://voice.example/?K"},
		"error code": {entry(proto.DynamicMessage{10: int32(-1), 20: "gone", 30: proto.DynamicMessage{50: "https://voice.example/?K"}}), ""},
		"no entry":   {[]byte{}, ""},
		"no info":    {entry(proto.DynamicMessage{20: "success"}), ""},
		"no host":    {link(proto.DynamicMessage{50: "/?K"}), ""},
		"no path":    {link(proto.DynamicMessage{30: "voice.example"}), ""},
	} {
		t.Run(name, func(t *testing.T) {
			answers <- x.answer
			m := c.parsePrivateMessage(voiceTestMessage(""))
			assert.Equal(t, x.link, voiceTestURL(t, m.Elements))
		})
	}
}

func TestVoiceLinkNoAnswer(t *testing.T) {
	wait := voiceLinkWait
	voiceLinkWait = 50 * time.Millisecond
	defer func() { voiceLinkWait = wait }()
	silent, _ := voiceTestClient(t)
	assert.Empty(t, voiceTestURL(t, silent.parseGroupMessage(voiceTestMessage("")).Elements))
	assert.Empty(t, voiceTestURL(t, silent.parsePrivateMessage(voiceTestMessage("")).Elements))
}

func TestVoiceLinkInMessage(t *testing.T) {
	c, _ := voiceTestClient(t) // 不回复请求: 发出请求则得到空链接
	assert.Equal(t, "http://grouptalk.c2c.qq.com/?K", voiceTestURL(t, c.parseGroupMessage(voiceTestMessage("/?K")).Elements))
	assert.Equal(t, "http://voice.example/?K", voiceTestURL(t, c.parsePrivateMessage(voiceTestMessage("http://voice.example/?K")).Elements))
}
