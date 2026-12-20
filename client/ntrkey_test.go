package client

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Ovler-Young/MiraiGo/client/pb/oidb"
	"github.com/Ovler-Young/MiraiGo/internal/proto"
)

func mustHex(t *testing.T, s string) []byte {
	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	return b
}

func oidbPayload(t *testing.T, result int32, body []byte) []byte {
	b, err := proto.Marshal(&oidb.OIDBSSOPkg{Command: 0x9067, ServiceType: 202, Result: result, Bodybuffer: body})
	require.NoError(t, err)
	return b
}

func TestBuildNTRKeyReqBody(t *testing.T) {
	// LagrangeGo BuildFetchRKeyReq body marshalled with the same protobuf library
	want := "0a130a05080110ca011206a80602b006011a0208022206080a08140802"
	assert.Equal(t, want, hex.EncodeToString(buildNTRKeyReqBody()))
}

func TestDecodeNTRKeyRsp(t *testing.T) {
	// LagrangeGo NTV2RichMediaResp with three keys (create time 1766188800):
	// type 10 "&rkey=AAAprivate" ttl 3600, type 20 "&rkey=BBBgroup" ttl 3600, type 2 "CCCnoprefix" ttl 7200
	body := mustHex(t, "0a070a05080110ca01225c0a1f0a1026726b65793d4141417072697661746510901c18012080ce97ca06280a"+
		"0a1d0a0e26726b65793d42424267726f757010901c18012080ce97ca0628140a1a0a0b4343436e6f70726566697810a03818012080ce97ca062802")
	keys, err := decodeNTRKeyRsp(oidbPayload(t, 0, body), time.Unix(1, 0))
	require.NoError(t, err)
	assert.Equal(t, []NTRKey{
		{Type: 10, RKey: "AAAprivate", CreateTime: 1766188800, TTL: 3600},
		{Type: 20, RKey: "BBBgroup", CreateTime: 1766188800, TTL: 3600},
		{Type: 2, RKey: "CCCnoprefix", CreateTime: 1766188800, TTL: 7200},
	}, keys)

	failed := proto.DynamicMessage{1: proto.DynamicMessage{2: uint32(5), 3: "denied"}}.Encode()
	_, err = decodeNTRKeyRsp(oidbPayload(t, 0, failed), time.Unix(1, 0))
	assert.ErrorContains(t, err, "rich media result unsuccessful: 5 msg: denied")

	// last: unpackOIDBPackage's pooled package keeps a non-zero Result for the next decode
	_, err = decodeNTRKeyRsp(oidbPayload(t, 1, nil), time.Unix(1, 0))
	assert.ErrorContains(t, err, "oidb result unsuccessful: 1")
}

func TestNTRKeyCache(t *testing.T) {
	var cache ntRKeyCache
	calls := 0
	fetch := func() ([]NTRKey, error) {
		calls++
		return []NTRKey{{Type: 10, RKey: "a", CreateTime: 1000, TTL: 3600}, {Type: 20, RKey: "b", CreateTime: 1000, TTL: 7200}}, nil
	}
	fail := func() ([]NTRKey, error) { calls++; return nil, errors.New("boom") }

	_, err := cache.get(time.Unix(1000, 0), fail)
	require.Error(t, err)

	keys, err := cache.get(time.Unix(1000, 0), fetch)
	require.NoError(t, err)
	assert.Len(t, keys, 2)

	// still valid shortly before create+ttl-margin: no new request
	_, err = cache.get(time.Unix(1000+3600, 0).Add(-ntRKeyMargin-time.Second), fetch)
	require.NoError(t, err)
	assert.Equal(t, 2, calls)

	// the type 10 key enters the margin: all keys are requested again
	_, err = cache.get(time.Unix(1000+3600, 0).Add(-ntRKeyMargin), fetch)
	require.NoError(t, err)
	assert.Equal(t, 3, calls)
}
