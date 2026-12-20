package client

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Ovler-Young/MiraiGo/client/pb/oidb"
	"github.com/Ovler-Young/MiraiGo/internal/proto"
)

func TestUnpackOIDBPackageDoesNotLeakPreviousResult(t *testing.T) {
	failed, err := proto.Marshal(&oidb.OIDBSSOPkg{Result: 5, ErrorMsg: "boom"})
	require.NoError(t, err)
	body, err := proto.Marshal(&oidb.D8A0RspBody{OptUint64GroupCode: 123})
	require.NoError(t, err)
	ok, err := proto.Marshal(&oidb.OIDBSSOPkg{Bodybuffer: body})
	require.NoError(t, err)

	err = unpackOIDBPackage(failed, &oidb.D8A0RspBody{})
	require.ErrorContains(t, err, "oidb result unsuccessful: 5 msg: boom")

	var rsp oidb.D8A0RspBody
	require.NoError(t, unpackOIDBPackage(ok, &rsp))
	require.Equal(t, int64(123), rsp.OptUint64GroupCode)
}
