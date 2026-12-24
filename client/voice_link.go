package client

import (
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/Ovler-Young/MiraiGo/client/pb/cmd0x346"
	"github.com/Ovler-Young/MiraiGo/client/pb/cmd0x388"
	"github.com/Ovler-Young/MiraiGo/client/pb/msg"
	"github.com/Ovler-Young/MiraiGo/internal/proto"
)

// voiceLinkWait 是等待语音下载链接的最长时间, 语音消息在此期间不会送达.
// 实测请求加下载不超过 2 秒; 一次历史消息请求 (上限 30 秒) 中可能有多条语音, 等待时间会累加
var voiceLinkWait = 4 * time.Second

// groupVoiceLink 返回群语音的下载链接, 无法取得时返回空字符串
func (c *QQClient) groupVoiceLink(m *msg.Message) string {
	if para := m.Body.RichText.Ptt.DownPara; len(para) != 0 {
		return "http://grouptalk.c2c.qq.com" + string(para)
	}
	return c.fetchVoiceLink("PttStore.GroupPttDown", buildGroupVoiceLinkReq(m), decodeGroupVoiceLinkRsp)
}

// privateVoiceLink 返回私聊语音的下载链接, 无法取得时返回空字符串
func (c *QQClient) privateVoiceLink(m *msg.Message) string {
	ptt := m.Body.RichText.Ptt
	if len(ptt.DownPara) != 0 {
		return string(ptt.DownPara)
	}
	peer := m.Head.FromUin.Unwrap()
	if peer == c.Uin {
		peer = m.Head.ToUin.Unwrap()
	}
	return c.fetchVoiceLink("PttCenterSvr.pb_pttCenter_CMD_REQ_APPLY_DOWNLOAD-1200",
		buildPrivateVoiceLinkReq(peer, ptt.FileUuid), decodePrivateVoiceLinkRsp)
}

func (c *QQClient) fetchVoiceLink(cmd string, req []byte, decode func([]byte) (string, error)) string {
	var link string
	seq, pkt := c.uniPacket(cmd, req)
	rsp, err := c.sendAndWaitDynamicTimeout(seq, pkt, voiceLinkWait)
	if err == nil {
		link, err = decode(rsp)
	}
	if err != nil {
		c.warning("get voice link error: %v", err)
	}
	return link
}

func buildGroupVoiceLinkReq(m *msg.Message) []byte {
	ptt := m.Body.RichText.Ptt
	payload, _ := proto.Marshal(&cmd0x388.D388ReqBody{
		NetType: proto.Uint32(3),
		Subcmd:  proto.Uint32(4),
		GetpttUrlReq: []*cmd0x388.GetPttUrlReq{{
			GroupCode:       proto.Uint64(uint64(m.Head.GroupInfo.GroupCode.Unwrap())),
			DstUin:          proto.Uint64(uint64(m.Head.ToUin.Unwrap())),
			FileMd5:         ptt.FileMd5,
			ReqTerm:         proto.Uint32(5),
			ReqPlatformType: proto.Uint32(9),
			InnerIp:         proto.Uint32(0),
			BuType:          proto.Uint32(3),
			BuildVer:        []byte("8.5.5"),
			FileId:          proto.Uint64(uint64(ptt.FileId.Unwrap())),
			FileKey:         ptt.GroupFileKey,
			Codec:           proto.Uint32(uint32(ptt.Format.Unwrap())),
		}},
	})
	return payload
}

func decodeGroupVoiceLinkRsp(payload []byte) (string, error) {
	body := new(cmd0x388.D388RspBody)
	if err := proto.Unmarshal(payload, body); err != nil {
		return "", errors.Wrap(err, "failed to unmarshal protobuf message")
	}
	if len(body.GetpttUrlRsp) == 0 {
		return "", errors.New("no voice in response")
	}
	rsp := body.GetpttUrlRsp[0]
	domain := rsp.Domain.Unwrap()
	if domain == "" {
		domain = string(rsp.DownDomain)
	}
	if rsp.Result.Unwrap() != 0 || domain == "" || len(rsp.DownPara) == 0 {
		return "", errors.Errorf("no link in response: result %d msg: %s", rsp.Result.Unwrap(), rsp.FailMsg)
	}
	return "http://" + domain + string(rsp.DownPara), nil
}

func buildPrivateVoiceLinkReq(peer int64, fileUUID []byte) []byte {
	return proto.DynamicMessage{
		1:   uint32(1200),                                                 // Cmd
		14:  proto.DynamicMessage{10: peer, 20: fileUUID, 501: uint32(1)}, // ApplyDownloadReq: Uin, Uuid, NeedHttpsUrl
		101: uint32(17),                                                   // BusinessId
		102: uint32(104),                                                  // ClientType
	}.Encode()
}

func decodePrivateVoiceLinkRsp(payload []byte) (string, error) {
	body := new(cmd0x346.C346RspBody)
	if err := proto.Unmarshal(payload, body); err != nil {
		return "", errors.Wrap(err, "failed to unmarshal protobuf message")
	}
	rsp := body.ApplyDownloadRsp
	if rsp == nil {
		return "", errors.New("no voice in response")
	}
	if info := rsp.DownloadInfo; rsp.RetCode == 0 && info != nil {
		if strings.HasPrefix(info.DownloadUrl, "http") {
			return info.DownloadUrl, nil
		}
		if info.DownloadDomain != "" && info.DownloadUrl != "" {
			return "http://" + info.DownloadDomain + info.DownloadUrl, nil
		}
	}
	return "", errors.Errorf("no link in response: result %d msg: %s", rsp.RetCode, rsp.RetMsg)
}
