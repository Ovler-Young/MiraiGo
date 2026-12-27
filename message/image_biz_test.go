package message

import (
	"encoding/hex"
	"testing"

	"github.com/Ovler-Young/MiraiGo/client/pb/msg"
	"github.com/Ovler-Young/MiraiGo/internal/proto"
)

// pbBytes encodes a length-delimited field; all payloads here are shorter than 128 bytes.
func pbBytes(num byte, payload ...byte) []byte {
	return append([]byte{num<<3 | 2, byte(len(payload))}, payload...)
}

func pbCat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// ntImageElem builds a servtype-48 common element; a negative bizType leaves the field out,
// side is 11 for a private chat image and 12 for a group image.
func ntImageElem(side byte, bizType int) *msg.Elem {
	metaData := pbCat([]byte{1 << 3, 100}, pbBytes(2, 0xAA)) // FileLen, PicMd5
	meta := pbCat(pbBytes(1, metaData...), pbBytes(2, 'a'))
	imgData := pbCat(pbBytes(2, 'f'), pbBytes(3, 'd')) // ImgURL, Domain
	elem1 := pbBytes(1, pbCat(pbBytes(1, meta...), pbBytes(2, imgData...))...)

	data := pbBytes(side, pbBytes(30, 'k')...) // friend/group { RKey }
	if bizType >= 0 {
		data = pbCat([]byte{1 << 3, byte(bizType)}, data)
	}
	elem2 := pbBytes(2, pbBytes(1, data...)...)
	return &msg.Elem{CommonElem: &msg.CommonElem{
		ServiceType: proto.Some[int32](48),
		PbElem:      pbCat(elem1, elem2),
	}}
}

func customFaceElem(t *testing.T, bizType uint32) *msg.Elem {
	t.Helper()
	cf := &msg.CustomFace{Md5: []byte{0xAA}}
	if bizType != 0 {
		b, err := proto.Marshal(&msg.ResvAttr{ImageBizType: proto.Some(bizType)})
		if err != nil {
			t.Fatal(err)
		}
		cf.PbReserve = b
	}
	return &msg.Elem{CustomFace: cf}
}

func TestParseMessageElemsNTImageBizType(t *testing.T) {
	tests := []struct {
		name string
		side byte
		nt   int
		cf   int // -1: no trailing CustomFace
		want ImageBizType
	}{
		{"group sticker", 12, 1, 0, CustomFaceImage},
		{"group photo", 12, 0, 0, UnknownBizType},
		{"group field absent", 12, -1, -1, UnknownBizType},
		{"group sticker, no CustomFace", 12, 1, -1, CustomFaceImage},
		{"CustomFace supplies the mark", 12, 0, 7, StickerImage},
		{"NT mark wins over CustomFace", 12, 1, 7, CustomFaceImage},
		{"private sticker", 11, 1, -1, CustomFaceImage},
		{"private photo", 11, 0, -1, UnknownBizType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			elems := []*msg.Elem{ntImageElem(tt.side, tt.nt)}
			if tt.cf >= 0 {
				elems = append(elems, customFaceElem(t, uint32(tt.cf)))
			}
			res := ParseMessageElems(elems)
			if len(res) != 1 {
				t.Fatalf("got %d elements, want 1", len(res))
			}
			var got ImageBizType
			switch e := res[0].(type) {
			case *GroupImageElement:
				got = e.ImageBizType
				if tt.side != 12 {
					t.Fatalf("got a group image for a private chat element")
				}
			case *FriendImageElement:
				got = e.ImageBizType
				if tt.side != 11 {
					t.Fatalf("got a private image for a group element")
				}
			default:
				t.Fatalf("unexpected element %T", res[0])
			}
			if got != tt.want {
				t.Errorf("ImageBizType = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestParseMessageElemsCustomFaceSummary(t *testing.T) {
	tests := []struct {
		name    string
		bizType byte
		summary string
		want    ImageBizType
	}{
		{"sticker summary", 0, "[动画表情]", CustomFaceImage},
		{"photo", 0, "", UnknownBizType},
		{"biz type kept", 7, "[动画表情]", StickerImage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// field layout as sent by current QQ clients: biz type, summary, a nested block and the rkey
			resv := pbCat([]byte{1 << 3, tt.bizType}, pbBytes(9, []byte(tt.summary)...),
				[]byte{0xAA, 0x01, 2, 1 << 3, 0}, // field 21 {1: 0}
				[]byte{0xF2, 0x01, 2, '&', 'r'})  // field 30, the rkey
			res := ParseMessageElems([]*msg.Elem{{CustomFace: &msg.CustomFace{Md5: []byte{0xAA}, PbReserve: resv}}})
			if len(res) != 1 {
				t.Fatalf("got %d elements, want 1", len(res))
			}
			if got := res[0].(*GroupImageElement).ImageBizType; got != tt.want {
				t.Errorf("ImageBizType = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestParseMessageElemsNotOnlineImageBizType(t *testing.T) {
	reserve := func(bizType uint32, summary string) *msg.NotOnlineImage_PbReserve {
		return &msg.NotOnlineImage_PbReserve{ImageBizType: proto.Some(bizType), TextSummary: proto.Some(summary)}
	}
	tests := []struct {
		name    string
		reserve *msg.NotOnlineImage_PbReserve
		want    ImageBizType
	}{
		{"biz type", reserve(1, ""), CustomFaceImage},
		{"sticker summary", reserve(0, "[动画表情]"), CustomFaceImage},
		{"biz type kept", reserve(7, "[动画表情]"), StickerImage},
		{"no mark", &msg.NotOnlineImage_PbReserve{Url: proto.Some("&rkey=k")}, UnknownBizType},
		{"no reserve data", nil, UnknownBizType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := ParseMessageElems([]*msg.Elem{{NotOnlineImage: &msg.NotOnlineImage{PbReserve: tt.reserve}}})
			if len(res) != 1 {
				t.Fatalf("got %d elements, want 1", len(res))
			}
			if got := res[0].(*FriendImageElement).ImageBizType; got != tt.want {
				t.Errorf("ImageBizType = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestParseMessageElemsPathlessOrigUrl(t *testing.T) {
	// some stored or re-delivered messages carry only the rkey query as OrigUrl
	const pathless = "&rkey=k&spec=0"
	tests := []struct {
		name string
		elem *msg.Elem
		want string
	}{
		{"group, pathless", &msg.Elem{CustomFace: &msg.CustomFace{Md5: []byte{0xAA}, OrigUrl: proto.Some(pathless)}},
			"https://gchat.qpic.cn/gchatpic_new/0/0-0-AA/0?term=2"},
		{"group, with path", &msg.Elem{CustomFace: &msg.CustomFace{Md5: []byte{0xAA}, OrigUrl: proto.Some("/gchatpic_new/1/2/0?term=2")}},
			"https://gchat.qpic.cn/gchatpic_new/1/2/0?term=2"},
		{"private, pathless", &msg.Elem{NotOnlineImage: &msg.NotOnlineImage{ResId: proto.Some("/r"), OrigUrl: proto.Some(pathless)}},
			"https://multimedia.nt.qq.com.cn/offpic_new/0/r/0?term=3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := ParseMessageElems([]*msg.Elem{tt.elem})
			if len(res) != 1 {
				t.Fatalf("got %d elements, want 1", len(res))
			}
			var got string
			switch e := res[0].(type) {
			case *GroupImageElement:
				got = e.Url
			case *FriendImageElement:
				got = e.Url
			default:
				t.Fatalf("unexpected element %T", res[0])
			}
			if got != tt.want {
				t.Errorf("Url = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNewGroupImageUrl(t *testing.T) {
	want := "https://gchat.qpic.cn/gchatpic_new/1/0-0-0AFF/0?term=2"
	if got := NewGroupImage("g", []byte{0x0A, 0xFF}, 7, 5, 3, 4, 1000).Url; got != want {
		t.Errorf("Url = %q, want %q", got, want)
	}
}

func TestImagePackStickerMark(t *testing.T) {
	private := func(bizType ImageBizType, flash bool) IRichMessageElement {
		return &FriendImageElement{ImageId: "/f", Md5: []byte{0xAA}, Width: 3, Height: 4, ImageBizType: bizType, Flash: flash}
	}
	group := func(bizType ImageBizType, flash bool, effect int32) IRichMessageElement {
		return &GroupImageElement{ImageId: "g", FileId: 7, Md5: []byte{0xAA}, Size: 5, Width: 3, Height: 4, ImageType: 2000,
			ImageBizType: bizType, Flash: flash, EffectID: effect}
	}
	const (
		summary = "5be58aa8e794bbe8a1a8e683855d" // [动画表情]

		// the image messages without their reserve, which is the last field of both
		privateBody = "0a022f661a022f663a01aa4004480352022f666801a00100"
		groupBody   = "1201672a04000000003807504260016a01aa880105a001d00fb00103b80104c80105"
		showBody    = "1201672a04110000003807504260016a01aa880105a001d00fb00103b80104c80105"
	)
	tests := []struct {
		name string
		elem IRichMessageElement
		want string // the first packed element
	}{
		{"private photo", private(0, false), "2218" + privateBody},
		{"private sticker", private(1, false), "222d" + privateBody + "ea0112" + "0801" + "420e" + summary},
		{"private flash", private(1, true), "aa031e0803121a1218" + privateBody},
		{"group photo", group(0, false, 0), "4225" + groupBody + "920200"},
		{"group sticker", group(1, false, 0), "4237" + groupBody + "920212" + "0801" + "4a0e" + summary},
		{"group flash", group(1, true, 0), "aa0328080312240a22" + groupBody},
		{"group show", group(1, false, 40000), "4231" + showBody + "92020c" + "0801" + "3a0808c0b80212027b7d"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := proto.Marshal(tt.elem.Pack()[0])
			if err != nil {
				t.Fatal(err)
			}
			if hex.EncodeToString(got) != tt.want {
				t.Errorf("packed %x, want %s", got, tt.want)
			}
		})
	}
}
