package client

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Ovler-Young/MiraiGo/client/pb/msg"
	"github.com/Ovler-Young/MiraiGo/internal/proto"
	"github.com/Ovler-Young/MiraiGo/message"
)

func TestTempMessageSaysWhatQQAnswered(t *testing.T) {
	const stranger = 10086
	c, answers := voiceTestClient(t)
	text := &message.SendingMessage{Elements: []message.IMessageElement{message.NewText("hello")}}
	for result, refusal := range map[int32]string{0: "", 16: "QQ refused the message: 16 no temporary session"} {
		answer, err := proto.Marshal(&msg.SendMessageResponse{Result: proto.Some(result), ErrMsg: proto.Some("no temporary session")})
		require.NoError(t, err)
		answers <- answer
		sent, err := (&TempSessionInfo{Source: GroupSource, GroupCode: voiceTestGroup, Sender: stranger, client: c}).SendMessage(text)
		if refusal != "" {
			assert.EqualError(t, err, refusal)
			assert.Nil(t, sent)
			continue
		}
		require.NoError(t, err)
		assert.NotZero(t, sent.Id)
		assert.NotZero(t, sent.Time)
		assert.EqualValues(t, voiceTestSelf, sent.Sender.Uin)
	}
}
