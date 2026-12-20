package client

import (
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"

	"github.com/Ovler-Young/MiraiGo/internal/proto"
)

// NTRKey 是 NT 图片下载链接所需的 rkey
type NTRKey struct {
	Type       uint32 // 10: 私聊, 20: 群聊, 2: 其他
	RKey       string // 已去除 "&rkey=" 前缀
	CreateTime int64  // unix 秒
	TTL        int64  // 秒
}

// ntRKeyMargin 在 rkey 过期前提前这么久视为失效并重新获取
const ntRKeyMargin = 5 * time.Minute

type ntRKeyCache struct {
	mu   sync.Mutex
	keys []NTRKey
}

func (k NTRKey) expired(now time.Time) bool {
	return !now.Before(time.Unix(k.CreateTime+k.TTL, 0).Add(-ntRKeyMargin))
}

// get 返回缓存的 rkey; 缓存为空或其中任一 rkey 即将过期时调用 fetch 重新获取
func (c *ntRKeyCache) get(now time.Time, fetch func() ([]NTRKey, error)) ([]NTRKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	valid := len(c.keys) > 0
	for _, k := range c.keys {
		if k.expired(now) {
			valid = false
			break
		}
	}
	if !valid {
		keys, err := fetch()
		if err != nil {
			return nil, err
		}
		c.keys = keys
	}
	return append([]NTRKey(nil), c.keys...), nil
}

// GetNTRKeys 获取 NT 图片下载所需的 rkey (私聊 10, 群聊 20, 2), 在过期前使用缓存
func (c *QQClient) GetNTRKeys() ([]NTRKey, error) {
	return c.ntRKeys.get(time.Now(), func() ([]NTRKey, error) {
		seq, pkt := c.uniPacket("OidbSvcTrpcTcp.0x9067_202", c.packOIDBPackage(0x9067, 202, buildNTRKeyReqBody()))
		rsp, err := c.sendAndWaitDynamic(seq, pkt)
		if err != nil {
			return nil, errors.Wrap(err, "send packet error")
		}
		keys, err := decodeNTRKeyRsp(rsp, time.Now())
		if err != nil {
			return nil, err
		}
		c.debug("fetched %d nt rkeys", len(keys))
		return keys, nil
	})
}

// buildNTRKeyReqBody 构造 NTV2RichMediaReq: 1 ReqHead, 4 DownloadRKey
func buildNTRKeyReqBody() []byte {
	return proto.DynamicMessage{
		1: proto.DynamicMessage{
			1: proto.DynamicMessage{1: uint32(1), 2: uint32(202)},   // Common: RequestId, Command
			2: proto.DynamicMessage{101: uint32(2), 102: uint32(1)}, // Scene: RequestType, BusinessType (SceneType 0 省略)
			3: proto.DynamicMessage{1: uint32(2)},                   // Client: AgentType
		},
		4: proto.DynamicMessage{1: []uint64{10, 20, 2}}, // DownloadRKey: Types
	}.Encode()
}

type ntV2RichMediaRsp struct {
	RespHead     *ntRichMediaRspHead `protobuf:"bytes,1,opt"`
	DownloadRKey *ntDownloadRKeyRsp  `protobuf:"bytes,4,opt"`
}

type ntRichMediaRspHead struct {
	RetCode uint32 `protobuf:"varint,2,opt"`
	Message string `protobuf:"bytes,3,opt"`
}

type ntDownloadRKeyRsp struct {
	RKeys []*ntRKeyInfo `protobuf:"bytes,1,rep"`
}

type ntRKeyInfo struct {
	RKey       string `protobuf:"bytes,1,opt"`
	TTLSec     uint64 `protobuf:"varint,2,opt"`
	CreateTime uint64 `protobuf:"varint,4,opt"`
	Type       uint32 `protobuf:"varint,5,opt"`
}

// decodeNTRKeyRsp 解析 0x9067_202 的 OIDB 回包; 缺少创建时间时以 now 代替
func decodeNTRKeyRsp(payload []byte, now time.Time) ([]NTRKey, error) {
	body := new(ntV2RichMediaRsp)
	if err := unpackOIDBPackage(payload, body); err != nil {
		return nil, errors.Wrap(err, "decode packet error")
	}
	if body.RespHead != nil && body.RespHead.RetCode != 0 {
		return nil, errors.Errorf("rich media result unsuccessful: %v msg: %v", body.RespHead.RetCode, body.RespHead.Message)
	}
	if body.DownloadRKey == nil || len(body.DownloadRKey.RKeys) == 0 {
		return nil, errors.New("no rkey in response")
	}
	keys := make([]NTRKey, 0, len(body.DownloadRKey.RKeys))
	for _, k := range body.DownloadRKey.RKeys {
		created := int64(k.CreateTime)
		if created == 0 {
			created = now.Unix()
		}
		keys = append(keys, NTRKey{
			Type:       k.Type,
			RKey:       strings.TrimPrefix(k.RKey, "&rkey="),
			CreateTime: created,
			TTL:        int64(k.TTLSec),
		})
	}
	return keys, nil
}
