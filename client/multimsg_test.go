package client

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Ovler-Young/MiraiGo/binary"
	"github.com/Ovler-Young/MiraiGo/client/internal/auth"
	"github.com/Ovler-Young/MiraiGo/client/internal/network"
	"github.com/Ovler-Young/MiraiGo/client/pb/longmsg"
	"github.com/Ovler-Young/MiraiGo/client/pb/msg"
	"github.com/Ovler-Young/MiraiGo/client/pb/multimsg"
	"github.com/Ovler-Young/MiraiGo/internal/proto"
)

type warningLogger struct {
	Logger
	warnings []string
}

func (l *warningLogger) Warning(format string, args ...any) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

// answerApplyDown connects c to a chat server that answers every packet with rsp, and counts the packets.
func answerApplyDown(t *testing.T, c *QQClient, rsp *multimsg.MultiRspBody) *atomic.Int32 {
	payload, err := proto.Marshal(rsp)
	require.NoError(t, err)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	require.NoError(t, c.TCP.Connect(l.Addr().String()))
	conn, err := l.Accept()
	require.NoError(t, err)
	packets := new(atomic.Int32)
	go func() {
		for buf := make([]byte, 4096); ; {
			if _, err := conn.Read(buf); err != nil {
				return
			}
			packets.Add(1)
			c.handlers.Range(func(seq uint16, h *handlerInfo) bool {
				c.handlers.Delete(seq)
				go func() { h.fun(decodeMultiApplyDownResponse(c, &network.Packet{Payload: payload})) }()
				return true
			})
		}
	}()
	return packets
}

func TestDownloadForwardMessage(t *testing.T) {
	limit := forwardDownloadLimit
	forwardDownloadLimit = 1200 * time.Millisecond
	defer func() { forwardDownloadLimit = limit }()

	key := []byte("0123456789abcdef")
	transmit, err := proto.Marshal(&msg.PbMultiMsgTransmit{PbItemList: []*msg.PbMultiMsgItem{{FileName: proto.String("MultiMsg")}}})
	require.NoError(t, err)
	long, err := proto.Marshal(&longmsg.LongRspBody{MsgDownRsp: []*longmsg.LongMsgDownRsp{{MsgContent: binary.GZipCompress(transmit)}}})
	require.NoError(t, err)
	encrypted := binary.NewTeaCipher(key).Encrypt(long)
	body := binary.NewWriterF(func(w *binary.Writer) {
		w.WriteByte(40)
		w.WriteUInt32(0)
		w.WriteUInt32(uint32(len(encrypted)))
		w.Write(encrypted)
	})

	for _, tc := range []struct {
		name     string
		answers  map[int32]time.Duration // delay of each try that is answered; the others hang
		notFound bool
		tries    int32
		warning  string // empty: the message arrives
	}{
		{name: "first try hangs", answers: map[int32]time.Duration{2: 0}, tries: 2},
		{name: "first try is slow", answers: map[int32]time.Duration{1: time.Second}, tries: 3},
		{name: "all tries hang", tries: 3, warning: "deadline exceeded"},
		{name: "unknown to QQ", notFound: true, tries: 0, warning: "message not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tries atomic.Int32
			stop := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				delay, ok := tc.answers[tries.Add(1)]
				if !ok {
					<-stop
					return
				}
				time.Sleep(delay)
				_, _ = w.Write(body)
			}))
			defer srv.Close()
			defer close(stop)

			rsp := &multimsg.MultiRspBody{}
			if !tc.notFound {
				rsp.MultimsgApplydownRsp = []*multimsg.MultiMsgApplyDownRsp{{
					ThumbDownPara:  []byte("/bundle"),
					MsgKey:         key,
					Uint32DownIp:   []int32{0x0100007f}, // 127.0.0.1
					Uint32DownPort: []int32{int32(srv.Listener.Addr().(*net.TCPAddr).Port)},
				}}
			}
			logger := &warningLogger{}
			c := &QQClient{ // NewClient would ask a QQ server for a key
				TCP:       &network.TCPClient{},
				transport: &network.Transport{Sig: &auth.SigInfo{}, Device: &auth.Device{}},
				logger:    logger,
			}
			packets := answerApplyDown(t, c, rsp)

			start := time.Now()
			m := c.DownloadForwardMessage("resid")
			assert.Less(t, time.Since(start), forwardDownloadLimit+500*time.Millisecond)
			assert.Equal(t, tc.tries, tries.Load())
			assert.EqualValues(t, 1, packets.Load())
			if tc.warning == "" {
				require.NotNil(t, m)
				assert.Equal(t, "MultiMsg", m.Items[0].FileName.Unwrap())
				assert.Empty(t, logger.warnings)
				return
			}
			assert.Nil(t, m)
			require.Len(t, logger.warnings, 1)
			assert.Contains(t, logger.warnings[0], tc.warning)
		})
	}

	// the decoder no longer runs under the recover of the packet loop
	_, err = decodeForward(nil, key)
	assert.ErrorContains(t, err, "malformed body")
}
