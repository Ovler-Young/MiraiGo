package client

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/Ovler-Young/MiraiGo/binary"
	"github.com/Ovler-Young/MiraiGo/client/internal/highway"
	"github.com/Ovler-Young/MiraiGo/client/internal/network"
	"github.com/Ovler-Young/MiraiGo/client/pb/longmsg"
	"github.com/Ovler-Young/MiraiGo/client/pb/msg"
	"github.com/Ovler-Young/MiraiGo/client/pb/multimsg"
	"github.com/Ovler-Young/MiraiGo/internal/proto"
	"github.com/Ovler-Young/MiraiGo/message"
	"github.com/Ovler-Young/MiraiGo/utils"
)

func init() {
	decoders["MultiMsg.ApplyUp"] = decodeMultiApplyUpResponse
	decoders["MultiMsg.ApplyDown"] = decodeMultiApplyDownResponse
}

// MultiMsg.ApplyUp
func (c *QQClient) buildMultiApplyUpPacket(data, hash []byte, buType int32, groupUin int64) (uint16, []byte) {
	req := &multimsg.MultiReqBody{
		Subcmd:       1,
		TermType:     5,
		PlatformType: 9,
		NetType:      3,
		BuildVer:     "8.2.0.1296",
		MultimsgApplyupReq: []*multimsg.MultiMsgApplyUpReq{
			{
				DstUin:  groupUin,
				MsgSize: int64(len(data)),
				MsgMd5:  hash,
				MsgType: 3,
			},
		},
		BuType: buType,
	}
	payload, _ := proto.Marshal(req)
	return c.uniPacket("MultiMsg.ApplyUp", payload)
}

// MultiMsg.ApplyUp
func decodeMultiApplyUpResponse(_ *QQClient, pkt *network.Packet) (any, error) {
	body := multimsg.MultiRspBody{}
	if err := proto.Unmarshal(pkt.Payload, &body); err != nil {
		return nil, errors.Wrap(err, "failed to unmarshal protobuf message")
	}
	if len(body.MultimsgApplyupRsp) == 0 {
		return nil, errors.New("rsp is empty")
	}
	rsp := body.MultimsgApplyupRsp[0]
	switch rsp.Result {
	case 0:
		return rsp, nil
	case 193:
		return nil, errors.New("too large")
	}
	return nil, errors.Errorf("unexpected multimsg apply up response: %d", rsp.Result)
}

// MultiMsg.ApplyDown
func (c *QQClient) buildMultiApplyDownPacket(resID string) (uint16, []byte) {
	req := &multimsg.MultiReqBody{
		Subcmd:       2,
		TermType:     5,
		PlatformType: 9,
		NetType:      3,
		BuildVer:     "8.2.0.1296",
		MultimsgApplydownReq: []*multimsg.MultiMsgApplyDownReq{
			{
				MsgResid: []byte(resID),
				MsgType:  3,
			},
		},
		BuType:         2,
		ReqChannelType: 2,
	}
	payload, _ := proto.Marshal(req)
	return c.uniPacket("MultiMsg.ApplyDown", payload)
}

// forwardSource is where a forwarded message can be downloaded, and the key to decrypt it.
type forwardSource struct {
	url string
	key []byte
}

// MultiMsg.ApplyDown
func decodeMultiApplyDownResponse(_ *QQClient, pkt *network.Packet) (any, error) {
	body := multimsg.MultiRspBody{}
	if err := proto.Unmarshal(pkt.Payload, &body); err != nil {
		return nil, errors.Wrap(err, "failed to unmarshal protobuf message")
	}
	if len(body.MultimsgApplydownRsp) == 0 {
		return nil, errors.New("message not found")
	}
	rsp := body.MultimsgApplydownRsp[0]

	if rsp.ThumbDownPara == nil {
		return nil, errors.New("message not found")
	}

	var prefix string
	if rsp.MsgExternInfo != nil && rsp.MsgExternInfo.ChannelType == 2 {
		prefix = "https://ssl.htdata.qq.com"
	} else {
		ma := body.MultimsgApplydownRsp[0]
		if len(rsp.Uint32DownIp) == 0 || len(ma.Uint32DownPort) == 0 {
			return nil, errors.New("message not found")
		}
		prefix = fmt.Sprintf("http://%s:%d", binary.UInt32ToIPV4Address(uint32(rsp.Uint32DownIp[0])), ma.Uint32DownPort[0])
	}
	return &forwardSource{url: prefix + string(rsp.ThumbDownPara), key: rsp.MsgKey}, nil
}

const forwardDownloadTries = 3

// forwardDownloadLimit bounds all tries of one download together. It stays within the 30 s of sendAndWait, because the
// decoder of group history runs under that limit and downloads long text messages through here.
var forwardDownloadLimit = 30 * time.Second

// forwardResolvers returns the system's resolver and a public one in China: outside China, the system may only be told
// addresses that are slow from there. The public one is asked over TCP, because over UDP a fifth of its answers got lost.
// Every connection gets new resolvers, because callers of the same one share a running lookup, even a dead one.
var forwardResolvers = func() (system, public *net.Resolver) {
	return new(net.Resolver), tcpResolver("114.114.114.114:53")
}

var forwardRoots *x509.CertPool // nil: the system's certificates

func tcpResolver(server string) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := new(net.Dialer).DialContext(ctx, "tcp", server)
		if err == nil {
			go func() { // a cancelled lookup would otherwise wait for its answer until it times out
				<-ctx.Done()
				_ = conn.Close()
			}()
		}
		return conn, err
	}}
}

// dialForwardTLS looks the host up at both resolvers and starts a TLS connection to every address as soon as it is known.
// It returns the first connection that completes a verified handshake. The other ones are closed.
func dialForwardTLS(ctx context.Context, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		ips  []net.IP
		conn net.Conn
		err  error
	}
	results := make(chan result)
	running := 0
	start := func(f func() result) {
		running++
		go func() {
			r := f()
			select {
			case results <- r:
			case <-ctx.Done():
				if r.conn != nil {
					_ = r.conn.Close()
				}
			}
		}()
	}
	system, public := forwardResolvers()
	start(func() result {
		ips, err := system.LookupIP(ctx, "ip", host)
		return result{ips: ips, err: err}
	})
	start(func() result {
		ips, err := public.LookupIP(ctx, "ip4", host+".") // the dot keeps local search domains out of the query
		return result{ips: ips, err: err}
	})
	dialer := &tls.Dialer{Config: &tls.Config{ServerName: host, RootCAs: forwardRoots}}
	dialed := make(map[string]bool)
	for ; running > 0; running-- {
		select {
		case r := <-results:
			if r.conn != nil {
				return r.conn, nil
			}
			if r.err != nil {
				err = r.err
			}
			for _, ip := range r.ips {
				server := net.JoinHostPort(ip.String(), port)
				if dialed[server] {
					continue
				}
				dialed[server] = true
				start(func() result {
					conn, err := dialer.DialContext(ctx, "tcp", server)
					return result{conn: conn, err: err}
				})
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, err
}

func getForward(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header["User-Agent"] = []string{"QQ/8.2.0.1296 CFNetwork/1126"}
	req.Header["Net-Type"] = []string{"Wifi"}
	// Every request opens a new connection: a shared one can be dead for minutes and stall every download. It is dialed with
	// the ctx of the request, because the transport itself does not stop a dial when its request is cancelled.
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(_ context.Context, network, addr string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, addr)
		},
		DialTLSContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			return dialForwardTLS(ctx, addr)
		},
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.Unwrap(err) // without the url, which holds a download key
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.Errorf("unexpected status %s", resp.Status)
	}
	return io.ReadAll(resp.Body)
}

// downloadForward starts another try when one fails or has not finished after a third of the limit, and returns the
// first body that arrives. Unfinished tries go on: on a bad path a good answer can take almost the whole limit.
func downloadForward(url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), forwardDownloadLimit)
	defer cancel()
	type result struct {
		body []byte
		err  error
	}
	results := make(chan result, forwardDownloadTries)
	var err error
	for started, failed := 0, 0; failed < forwardDownloadTries; {
		if started < forwardDownloadTries {
			started++
			go func() {
				body, err := getForward(ctx, url)
				results <- result{body, err}
			}()
		}
		select {
		case r := <-results:
			if r.err == nil {
				return r.body, nil
			}
			failed++
			err = r.err
		case <-time.After(forwardDownloadLimit / forwardDownloadTries):
		}
	}
	return nil, err
}

func decodeForward(b, key []byte) (_ *msg.PbMultiMsgTransmit, err error) {
	defer func() {
		if r := recover(); r != nil { // binary.Reader panics on truncated data
			err = errors.Errorf("malformed body: %v", r)
		}
	}()
	if b[0] != 40 {
		return nil, errors.New("unexpected body data")
	}
	tea := binary.NewTeaCipher(key)
	r := binary.NewReader(b[1:])
	i1 := r.ReadInt32()
	i2 := r.ReadInt32()
	if i1 > 0 {
		r.ReadBytes(int(i1)) // im msg head
	}
	data := tea.Decrypt(r.ReadBytes(int(i2)))
	lb := longmsg.LongRspBody{}
	if err = proto.Unmarshal(data, &lb); err != nil {
		return nil, errors.Wrap(err, "failed to unmarshal protobuf message")
	}
	msgContent := lb.MsgDownRsp[0].MsgContent
	if msgContent == nil {
		return nil, errors.New("message content is empty")
	}
	uc := binary.GZipUncompress(msgContent)
	mt := msg.PbMultiMsgTransmit{}
	if err = proto.Unmarshal(uc, &mt); err != nil {
		return nil, errors.Wrap(err, "failed to unmarshal protobuf message")
	}
	return &mt, nil
}

type forwardMsgLinker struct {
	items map[string]*msg.PbMultiMsgItem
}

func (l *forwardMsgLinker) link(name string) *message.ForwardMessage {
	item := l.items[name]
	if item == nil {
		return nil
	}
	nodes := make([]*message.ForwardNode, 0, len(item.Buffer.Msg))
	for _, m := range item.Buffer.Msg {
		name := m.Head.FromNick.Unwrap()
		if m.Head.MsgType.Unwrap() == 82 && m.Head.GroupInfo != nil {
			name = m.Head.GroupInfo.GroupCard.Unwrap()
		}

		msgElems := message.ParseMessageElems(m.Body.RichText.Elems)
		for i, elem := range msgElems {
			if forward, ok := elem.(*message.ForwardElement); ok {
				if forward.FileName != "" {
					msgElems[i] = l.link(forward.FileName) // 递归处理嵌套转发
				}
			}
		}

		gid := int64(0) // 给群号一个缺省值0，防止在读合并转发的私聊内容时候会报错
		if m.Head.GroupInfo != nil {
			gid = m.Head.GroupInfo.GroupCode.Unwrap()
		}
		nodes = append(nodes, &message.ForwardNode{
			GroupId:    gid,
			SenderId:   m.Head.FromUin.Unwrap(),
			SenderName: name,
			Time:       m.Head.MsgTime.Unwrap(),
			Message:    msgElems,
		})
	}
	return &message.ForwardMessage{Nodes: nodes}
}

func (c *QQClient) GetForwardMessage(resID string) *message.ForwardMessage {
	m := c.DownloadForwardMessage(resID)
	if m == nil {
		return nil
	}
	linker := forwardMsgLinker{
		items: make(map[string]*msg.PbMultiMsgItem),
	}
	for _, item := range m.Items {
		linker.items[item.FileName.Unwrap()] = item
	}
	return linker.link("MultiMsg")
}

func (c *QQClient) fetchForward(resID string) (*msg.PbMultiMsgTransmit, error) {
	i, err := c.sendAndWait(c.buildMultiApplyDownPacket(resID))
	if err != nil {
		return nil, err
	}
	src := i.(*forwardSource)
	b, err := downloadForward(src.url)
	if err != nil {
		return nil, errors.Wrap(err, "failed to download")
	}
	return decodeForward(b, src.key)
}

func (c *QQClient) DownloadForwardMessage(resId string) *message.ForwardElement {
	multiMsg, err := c.fetchForward(resId)
	if err != nil {
		c.warning("get forward message %v failed: %v", resId, err)
		return nil
	}
	if multiMsg.PbItemList == nil { // the usual answer for the long text id that many ordinary messages carry
		c.debug("forward message %v has no items", resId)
		return nil
	}
	var pv bytes.Buffer
	for i := 0; i < int(math.Min(4, float64(len(multiMsg.Msg)))); i++ {
		m := multiMsg.Msg[i]
		sender := m.Head.FromNick.Unwrap()
		if m.Head.MsgType.Unwrap() == 82 && m.Head.GroupInfo != nil {
			sender = m.Head.GroupInfo.GroupCard.Unwrap()
		}
		brief := message.ToReadableString(message.ParseMessageElems(multiMsg.Msg[i].Body.RichText.Elems))
		fmt.Fprintf(&pv, `<title size="26" color="#777777">%s: %s</title>`, sender, brief)
	}
	return genForwardTemplate(
		resId, pv.String(),
		fmt.Sprintf("查看 %d 条转发消息", len(multiMsg.Msg)),
		time.Now().UnixNano(),
		multiMsg.PbItemList,
	)
}

func forwardDisplay(resID, fileName, preview, summary string) string {
	sb := strings.Builder{}
	sb.WriteString(`<?xml version='1.0' encoding='UTF-8'?><msg serviceID="35" templateID="1" action="viewMultiMsg" brief="[聊天记录]" `)
	if resID != "" {
		sb.WriteString(`m_resid="`)
		sb.WriteString(resID)
		sb.WriteString("\" ")
	}
	sb.WriteString(`m_fileName="`)
	sb.WriteString(fileName)
	sb.WriteString(`" tSum="3" sourceMsgId="0" url="" flag="3" adverSign="0" multiMsgFlag="0"><item layout="1"><title color="#000000" size="34">群聊的聊天记录</title> `)
	sb.WriteString(preview)
	sb.WriteString(`<hr></hr><summary size="26" color="#808080">`)
	sb.WriteString(summary)
	// todo: 私聊的聊天记录？
	sb.WriteString(`</summary></item><source name="聊天记录"></source></msg>`)
	return sb.String()
}

func (c *QQClient) NewForwardMessageBuilder(groupCode int64) *ForwardMessageBuilder {
	return &ForwardMessageBuilder{
		c:         c,
		groupCode: groupCode,
	}
}

type ForwardMessageBuilder struct {
	c         *QQClient
	groupCode int64
	objs      []*msg.PbMultiMsgItem
}

// NestedNode 返回一个嵌套转发节点，其内容将会被 Builder 重定位
func (builder *ForwardMessageBuilder) NestedNode() *message.ForwardElement {
	filename := strconv.FormatInt(time.Now().UnixNano(), 10) // 大概率不会重复
	return &message.ForwardElement{FileName: filename}
}

// Link 将真实的消息内容填充 reloc
func (builder *ForwardMessageBuilder) Link(reloc *message.ForwardElement, fmsg *message.ForwardMessage) {
	seq := builder.c.nextGroupSeq()
	m := fmsg.PackForwardMessage(seq, rand.Int31(), builder.groupCode)
	builder.objs = append(builder.objs, &msg.PbMultiMsgItem{
		FileName: proto.String(reloc.FileName),
		Buffer: &msg.PbMultiMsgNew{
			Msg: m,
		},
	})
	reloc.Content = forwardDisplay("", reloc.FileName, fmsg.Preview(), fmt.Sprintf("查看 %d 条转发消息", fmsg.Length()))
}

// Main 最外层的转发消息, 调用该方法后即上传消息
func (builder *ForwardMessageBuilder) Main(m *message.ForwardMessage) *message.ForwardElement {
	if m.Length() > 200 {
		return nil
	}
	c := builder.c
	seq := c.nextGroupSeq()
	fm := m.PackForwardMessage(seq, rand.Int31(), builder.groupCode)
	const filename = "MultiMsg"
	builder.objs = append(builder.objs, &msg.PbMultiMsgItem{
		FileName: proto.String(filename),
		Buffer: &msg.PbMultiMsgNew{
			Msg: fm,
		},
	})
	trans := &msg.PbMultiMsgTransmit{
		Msg:        fm,
		PbItemList: builder.objs,
	}
	b, _ := proto.Marshal(trans)
	data := binary.GZipCompress(b)
	hash := md5.Sum(data)
	rsp, body, err := c.multiMsgApplyUp(builder.groupCode, data, hash[:], 2)
	if err != nil {
		return nil
	}
	content := forwardDisplay(rsp.MsgResid, utils.RandomString(32), m.Preview(), fmt.Sprintf("查看 %d 条转发消息", m.Length()))
	bodyHash := md5.Sum(body)
	input := highway.Transaction{
		CommandID: 27,
		Ticket:    rsp.MsgSig,
		Body:      bytes.NewReader(body),
		Sum:       bodyHash[:],
		Size:      int64(len(body)),
	}
	_, err = c.highwaySession.Upload(input)
	if err != nil {
		return nil
	}
	return &message.ForwardElement{
		FileName: filename,
		Content:  content,
		ResId:    rsp.MsgResid,
	}
}
