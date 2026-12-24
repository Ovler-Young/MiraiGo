package client

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/debug"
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
	"github.com/Ovler-Young/MiraiGo/message"
)

type warningLogger struct {
	Logger
	warnings, debugs []string
}

func (l *warningLogger) Warning(format string, args ...any) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

func (l *warningLogger) Debug(format string, args ...any) {
	l.debugs = append(l.debugs, fmt.Sprintf(format, args...))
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
	encode := func(items ...*msg.PbMultiMsgItem) []byte {
		transmit, err := proto.Marshal(&msg.PbMultiMsgTransmit{PbItemList: items})
		require.NoError(t, err)
		long, err := proto.Marshal(&longmsg.LongRspBody{MsgDownRsp: []*longmsg.LongMsgDownRsp{{MsgContent: binary.GZipCompress(transmit)}}})
		require.NoError(t, err)
		encrypted := binary.NewTeaCipher(key).Encrypt(long)
		return binary.NewWriterF(func(w *binary.Writer) {
			w.WriteByte(40)
			w.WriteUInt32(0)
			w.WriteUInt32(uint32(len(encrypted)))
			w.Write(encrypted)
		})
	}

	for _, tc := range []struct {
		name     string
		answers  map[int32]time.Duration // delay of each try that is answered; the others hang
		notFound bool
		noItems  bool
		tries    int32
		warning  string // empty: the message arrives, unless noItems
	}{
		{name: "first try hangs", answers: map[int32]time.Duration{2: 0}, tries: 2},
		{name: "first try is slow", answers: map[int32]time.Duration{1: time.Second}, tries: 3},
		{name: "all tries hang", tries: 3, warning: "deadline exceeded"},
		{name: "unknown to QQ", notFound: true, tries: 0, warning: "message not found"},
		{name: "answer without items", answers: map[int32]time.Duration{1: 0}, noItems: true, tries: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := encode(&msg.PbMultiMsgItem{FileName: proto.String("MultiMsg")})
			if tc.noItems {
				body = encode()
			}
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
			if tc.noItems {
				assert.Nil(t, m)
				assert.Empty(t, logger.warnings)
				assert.Len(t, logger.debugs, 1)
				return
			}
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
	_, err := decodeForward(nil, key)
	assert.ErrorContains(t, err, "malformed body")
}

// serveDNS answers every lookup with ips, or not at all if ips is nil, and counts its open connections.
func serveDNS(t *testing.T, open *atomic.Int32, ips ...string) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			open.Add(1)
			go func() {
				defer open.Add(-1)
				defer conn.Close()
				query := make([]byte, 512)
				n, err := conn.Read(query)
				if err != nil { // the lookup was cancelled before it asked
					return
				}
				question := query[14 : 14+bytes.IndexByte(query[14:n], 0)+5]
				answer := append([]byte{query[2], query[3], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}, question...)
				if question[len(question)-3] == 1 { // an A record, not AAAA
					answer[7] = byte(len(ips))
					for _, ip := range ips {
						answer = append(answer, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4)
						answer = append(answer, net.ParseIP(ip).To4()...)
					}
				}
				if ips != nil {
					_, _ = conn.Write(append([]byte{0, byte(len(answer))}, answer...))
				}
				_, _ = io.Copy(io.Discard, conn) // until the client closes
			}()
		}
	}()
	return l.Addr().String()
}

func TestDownloadForwardAddresses(t *testing.T) {
	limit, resolvers := forwardDownloadLimit, forwardResolvers
	forwardDownloadLimit = 2 * time.Second
	defer func() { forwardDownloadLimit, forwardResolvers, forwardRoots = limit, resolvers, nil }()
	defer debug.SetGCPercent(debug.SetGCPercent(-1)) // it would close forgotten connections

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"example.com"}, NotAfter: time.Now().Add(time.Hour)}
	untrusted, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	require.NoError(t, err)

	const fast, slow, bad, silent, equal = "127.0.0.1", "127.0.0.2", "127.0.0.3", "127.0.0.4", "127.0.0.5"
	var open atomic.Int32
	port := "0"
	for _, ip := range []string{fast, slow, bad, equal} {
		ip := ip
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, ip)
		}))
		require.NoError(t, srv.Listener.Close())
		srv.Listener, err = net.Listen("tcp", ip+":"+port)
		require.NoError(t, err)
		_, port, _ = net.SplitHostPort(srv.Listener.Addr().String())
		srv.Config.ErrorLog = log.New(io.Discard, "", 0)
		srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				open.Add(1)
			case http.StateClosed:
				open.Add(-1)
			}
		}
		srv.TLS = &tls.Config{}
		switch ip {
		case slow:
			srv.TLS.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
				time.Sleep(300 * time.Millisecond)
				return nil, nil
			}
		case bad:
			srv.TLS.Certificates = []tls.Certificate{{Certificate: [][]byte{untrusted}, PrivateKey: key}}
		}
		srv.StartTLS()
		defer srv.Close()
		if ip == fast { // the servers other than bad share the certificate of httptest
			forwardRoots = x509.NewCertPool()
			forwardRoots.AddCert(srv.Certificate())
		}
	}
	l, err := net.Listen("tcp", silent+":"+port) // connects, but never answers a handshake
	require.NoError(t, err)
	defer l.Close()

	nothingLeft := func() bool {
		stacks := make([]byte, 1<<20)
		stacks = stacks[:runtime.Stack(stacks, true)]
		return open.Load() == 0 && !bytes.Contains(stacks, []byte("dialForwardTLS")) && !bytes.Contains(stacks, []byte("tcpResolver"))
	}
	for _, tc := range []struct {
		name           string
		system, public []string // addresses each resolver answers with; nil: it hangs
		want           string   // address that is used, or the error
	}{
		{"slow address and fast one", []string{slow}, []string{fast}, fast},
		{"both in one answer", []string{slow, fast}, []string{slow}, fast},
		{"system lookup fails", []string{}, []string{fast}, fast},
		{"public lookup fails", []string{fast}, []string{}, fast},
		{"system lookup hangs", nil, []string{fast}, fast},
		{"public lookup hangs", []string{fast}, nil, fast},
		{"fast address has a bad certificate", []string{bad, silent}, []string{slow}, slow},
		{"only bad certificates", []string{bad}, []string{bad}, "certificate signed by unknown authority"},
		{"no address answers", []string{silent}, []string{silent}, "deadline exceeded"},
		{"both lookups hang", nil, nil, "deadline exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			system, public := serveDNS(t, &open, tc.system...), serveDNS(t, &open, tc.public...)
			forwardResolvers = func() (_, _ *net.Resolver) { return tcpResolver(system), tcpResolver(public) }

			start := time.Now()
			body, err := downloadForward("https://example.com:" + port + "/bundle")
			if net.ParseIP(tc.want) != nil {
				assert.NoError(t, err)
				assert.Equal(t, tc.want, string(body))
				assert.Less(t, time.Since(start), forwardDownloadLimit/forwardDownloadTries) // by the first try
			} else {
				assert.ErrorContains(t, err, tc.want)
				assert.Less(t, time.Since(start), forwardDownloadLimit+500*time.Millisecond)
			}

			assert.Eventually(t, nothingLeft, time.Second, 10*time.Millisecond, "a goroutine or connection is left")
		})
	}

	// of equally fast addresses, now and then a second one completes its handshake too
	server := serveDNS(t, &open, fast, equal)
	forwardResolvers = func() (_, _ *net.Resolver) { return tcpResolver(server), tcpResolver(server) }
	for i := 0; i < 50; i++ {
		_, err := downloadForward("https://example.com:" + port + "/bundle")
		require.NoError(t, err)
	}
	assert.Eventually(t, nothingLeft, time.Second, 10*time.Millisecond, "a goroutine or connection is left")
}

func TestForwardWithUnreadablePart(t *testing.T) {
	inner := func(uin int64, nick string, time int32, elem *msg.Elem) *msg.Message {
		return &msg.Message{
			Head: &msg.MessageHead{FromUin: proto.Int64(uin), FromNick: proto.String(nick), MsgTime: proto.Int32(time)},
			Body: &msg.MessageBody{RichText: &msg.RichText{Elems: []*msg.Elem{elem}}},
		}
	}
	text := func(s string) *msg.Elem { return &msg.Elem{Text: &msg.Text{Str: proto.String(s)}} }
	voice := &msg.Elem{CommonElem: &msg.CommonElem{
		ServiceType: proto.Int32(48), BusinessType: proto.Int32(22),
		PbElem: []byte{0x0A, 5, 0x0A, 3, 0x12, 1, 'u'}, // only the file id
	}}
	linker := forwardMsgLinker{items: map[string]*msg.PbMultiMsgItem{"MultiMsg": {Buffer: &msg.PbMultiMsgNew{Msg: []*msg.Message{
		inner(1, "a", 100, text("before")), inner(2, "b", 200, voice), inner(3, "c", 300, text("after")),
	}}}}}
	assert.Equal(t, []*message.ForwardNode{
		{SenderId: 1, SenderName: "a", Time: 100, Message: []message.IMessageElement{message.NewText("before")}},
		{SenderId: 2, SenderName: "b", Time: 200, Message: []message.IMessageElement{message.NewText("[语音无法读取]")}},
		{SenderId: 3, SenderName: "c", Time: 300, Message: []message.IMessageElement{message.NewText("after")}},
	}, linker.link("MultiMsg").Nodes)
}
