package message

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/Ovler-Young/MiraiGo/client/pb/msg"
	"github.com/Ovler-Young/MiraiGo/internal/proto"
)

func Test_mergeContinuousTextMessages(t *testing.T) {
	msg := NewSendingMessage()
	msg.Append(NewText("短片段一"))
	msg.Append(NewText(strings.Repeat("长一", 800))) // 6*800
	msg.Append(NewText("短片段二"))
	msg.Append(NewText(strings.Repeat("长二", 1200))) // 6*1200
	msg.Append(NewText("短片段三"))

	// 总长度为 12036
	totalSize := EstimateLength(msg.Elements)
	expectedPart := (totalSize + MaxMessageSize - 1) / MaxMessageSize

	messages := SplitLongMessage(msg)
	// 应分为 3段
	if len(messages) != expectedPart {
		t.Errorf("should split into %v part", expectedPart)
	}
	partsSize := 0
	for idx, message := range messages {
		partSize := EstimateLength(message.Elements)
		if partSize > MaxMessageSize {
			t.Errorf("part %v size=%v is more than %v", idx, partSize, MaxMessageSize)
		}
		partsSize += partSize
	}
	if partsSize != totalSize {
		t.Errorf("parts size sum=%v is not equal to total size=%v", partsSize, totalSize)
	}
}

func TestParseMessageElemsUnreadableMedia(t *testing.T) {
	file := pbBytes(1, pbBytes(1, pbCat(pbBytes(1, 1<<3, 100), pbBytes(2, 'u'))...)...) // size and file id, no picture data
	for _, tc := range []struct {
		name         string
		businessType int32
		body         []byte
		want         string
	}{
		{"private voice", 12, file, "[语音无法读取]"},
		{"group voice", 22, file, "[语音无法读取]"},
		{"group video", 21, pbCat(file, pbBytes(2, pbBytes(1, pbBytes(12)...)...)), "[视频无法读取]"},
		{"nothing in it", 20, nil, "[媒体内容无法读取]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			media := &msg.Elem{CommonElem: &msg.CommonElem{
				ServiceType: proto.Int32(48), BusinessType: proto.Int32(tc.businessType), PbElem: tc.body,
			}}
			before, after := &msg.Elem{Text: &msg.Text{Str: proto.String("a")}}, &msg.Elem{Text: &msg.Text{Str: proto.String("b")}}
			assert.Equal(t, []IMessageElement{NewText("a"), NewText(tc.want), NewText("b")},
				ParseMessageElems([]*msg.Elem{before, media, after}))
		})
	}
}

// The elements have the layout of ones QQ sent; names and numbers are made up.
// A newer QQ client leaves Attr6Buf empty and names the person in PbReserve only.
func TestParseMessageElemsAt(t *testing.T) {
	unhex := func(s string) []byte {
		b, err := hex.DecodeString(s)
		assert.NoError(t, err)
		return b
	}
	parse := func(str, attr6, pbReserve string) IMessageElement {
		res := ParseMessageElems([]*msg.Elem{{Text: &msg.Text{
			Str:       proto.String(str),
			Attr6Buf:  unhex(attr6),
			PbReserve: unhex(pbReserve),
		}}})
		assert.Len(t, res, 1)
		return res[0]
	}

	// one person, number 1234567890
	assert.Equal(t, NewAt(1234567890, "@某人"), parse("@某人", "", "180220d285d8cc0428004a005800"))
	// one person, with Attr6Buf
	assert.Equal(t, NewAt(1234567890, "@某人"), parse("@某人", "00010000000300499602d20000", "1802200028004a005800"))
	// everyone, with and without Attr6Buf
	assert.Equal(t, NewAt(0, "@全体成员"), parse("@全体成员", "00010000000501000000000000", "1801200028004a03616c6c5800"))
	assert.Equal(t, NewAt(0, "@全体成员"), parse("@全体成员", "", "1801200028004a03616c6c5800"))
	// one person without any number stays text
	assert.Equal(t, NewText("@某人"), parse("@某人", "", "1802200028004a03755f785800"))
}
