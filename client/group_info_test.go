package client

import (
	"testing"

	"github.com/Ovler-Young/MiraiGo/client/internal/network"
	"github.com/Ovler-Young/MiraiGo/client/pb/oidb"
	"github.com/Ovler-Young/MiraiGo/internal/proto"
)

func groupInfoPacket(t *testing.T, name, longName string) *network.Packet {
	t.Helper()
	info, err := proto.Marshal(&oidb.D88DGroupInfo{GroupName: []byte(name)})
	if err != nil {
		t.Fatal(err)
	}
	if longName != "" {
		// field 89, wire type 2
		info = append(info, 0xca, 0x05, byte(len(longName)))
		info = append(info, longName...)
	}
	// RspGroupInfo{GroupCode: 1, GroupInfo: info}
	rspInfo := append([]byte{0x08, 0x01, 0x1a, byte(len(info))}, info...)
	// D88DRspBody{RspGroupInfo: [rspInfo]}
	body := append([]byte{0x0a, byte(len(rspInfo))}, rspInfo...)
	payload, err := proto.Marshal(&oidb.OIDBSSOPkg{Bodybuffer: body})
	if err != nil {
		t.Fatal(err)
	}
	return &network.Packet{Payload: payload}
}

func TestDecodeGroupInfoName(t *testing.T) {
	const cut = "CP33场取预定12.20截止【"
	const full = "CP33场取预定12.20截止【花间留晚&明日再写】"
	for _, tc := range []struct{ name, longName, want string }{
		{cut, full, full},
		{cut, "", cut},
	} {
		rsp, err := decodeGroupInfoResponse(nil, groupInfoPacket(t, tc.name, tc.longName))
		if err != nil {
			t.Fatal(err)
		}
		if got := rsp.(*GroupInfo).Name; got != tc.want {
			t.Errorf("long name %q: got %q, want %q", tc.longName, got, tc.want)
		}
	}
}

func TestResolveGroupNameKeepsFullName(t *testing.T) {
	c := &QQClient{}
	const full = "CP33场取预定12.20截止【花间留晚&明日再写】"
	for _, tc := range []struct{ cached, name, want string }{
		{full, "CP33场取预定12.20截止【", full}, // cut copy of the cached name
		{full, "", full},     // no name reported
		{full, "新群名", "新群名"}, // rename to a name that cannot be cut
		{"超级可可桃音乐战舰", "超级可可", "超级可可"}, // short prefix is a real rename
	} {
		if got := c.resolveGroupName(1, tc.cached, tc.name); got != tc.want {
			t.Errorf("resolveGroupName(%q, %q) = %q, want %q", tc.cached, tc.name, got, tc.want)
		}
	}
}

func TestGroupNameMayBeCut(t *testing.T) {
	for name, want := range map[string]bool{
		"祝大家新年钱多奢侈会":            true,  // 30 bytes
		"CP33场取预定中【花间":          true,  // 28 bytes
		"超级可可桃音乐战舰\xf0\x9f\x8d": true,  // broken last character
		"祝大家新年钱多奢侈会享受":          false, // 36 bytes
		"新群名":                   false,
	} {
		if got := groupNameMayBeCut(name); got != want {
			t.Errorf("groupNameMayBeCut(%q) = %v, want %v", name, got, want)
		}
	}
}
