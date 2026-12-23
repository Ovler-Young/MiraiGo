package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Ovler-Young/MiraiGo/client/internal/auth"
	"github.com/Ovler-Young/MiraiGo/utils"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// albumLog keeps the warnings of a client.
type albumLog struct {
	Logger
	warnings []string
}

func (l *albumLog) Warning(format string, args ...any) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

// readAlbumUpload lets answer play the web server and returns the requests that reached it.
func readAlbumUpload(t *testing.T, answer roundTrip) (items []*GroupAlbumItem, sent []*http.Request, err error) {
	items, sent, _, err = readAlbumUploadLogged(t, answer)
	return items, sent, err
}

func readAlbumUploadLogged(t *testing.T, answer roundTrip) (items []*GroupAlbumItem, sent []*http.Request, warnings []string, err error) {
	transport := utils.Client.Transport
	defer func() { utils.Client.Transport = transport }()
	utils.Client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		sent = append(sent, req)
		return answer(req)
	})
	log := &albumLog{}
	c := &QQClient{Uin: 10000, logger: log, sig: &auth.SigInfo{SKey: []byte("SECRET1"), PsKeyMap: map[string][]byte{"qzone.qq.com": []byte("SECRET2")}}}
	items, err = c.GetGroupAlbumUpload(123456, "V0album", "2147483669")
	if err != nil {
		assert.Empty(t, items)
		for _, private := range []string{"SECRET", "groupphoto", "V0album", "123456"} {
			assert.NotContains(t, err.Error(), private)
		}
	}
	for _, warning := range log.warnings {
		for _, private := range []string{"SECRET", "groupphoto", "V0album", "123456", "g_tk", "https://", "nick", "\n"} {
			assert.NotContains(t, warning, private)
		}
	}
	return items, sent, log.warnings, err
}

func albumPage(data string) roundTrip {
	return func(*http.Request) (*http.Response, error) {
		page := "<html><script>window.syncData = " + data + ";</script><script>var uin = window.syncData.loginUin;</script></html>"
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(page))}, nil
	}
}

func TestGetGroupAlbumUpload(t *testing.T) {
	pictures := `[
		{"lloc":"original","origin_size":9,"photourl":{"0":{"url":"https://p/0"},"1":{"url":"https://p/1"},"11":{"url":"https://p/11"}}},
		{"lloc":"large","photourl":[{"url":"https://p/0"},{"url":"//p/1"}]},
		{"lloc":"small","photourl":{"1":null,"11":{"url":"http://p/11"}}},
		{"lloc":"video","videoflag":1,"photourl":{"1":{"url":"https://p/cover"}},"videodata":{"videourl":"https://v/1","videourls":{"3":{"url":"https://v/3"}}}},
		{"lloc":"short","videoflag":1,"videodata":{"videourl":"https://v/1"}},
		{"lloc":"encoding","videoflag":1,"photourl":{"1":{"url":"https://p/cover"}},"videodata":{"videostatus":1}}]`
	want := `[
		{"id":"original","type":"image","url":"https://p/0"},
		{"id":"large","type":"image","url":"https://p/1"},
		{"id":"small","type":"image","url":"http://p/11"},
		{"id":"video","type":"video","url":"https://v/3"},
		{"id":"short","type":"video","url":"https://v/1"},
		{"id":"encoding","type":"video","url":""}]`
	for name, detail := range map[string]string{
		"list":   `[{},{},{},{},{"summary":"};</script>"},{"picdata":` + pictures + `}]`,
		"object": `{"5":{"picdata":` + pictures + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			items, sent, err := readAlbumUpload(t, albumPage(`{"detail_data":{"singledetail":`+detail+`},"loginUin":10000}`))
			require.NoError(t, err)
			got, err := json.Marshal(items)
			require.NoError(t, err)
			assert.JSONEq(t, want, string(got))

			require.Len(t, sent, 1)
			assert.Equal(t, "https://h5.qzone.qq.com/groupphoto/inqq/detail/https%3A%2F%2Fmobile.qzone.qq.com%2Fphoto%2Fgroup%2Fbatch"+
				"%3Fi%3DV0album%26u%3D123456%26p%3D2147483669%26a%3D422%26v%3D2%26cmd%3D2/groupphoto?_wv=3&_proxy=1", sent[0].URL.String())
			assert.Equal(t, "uin=o10000; skey=SECRET1; p_uin=o10000; p_skey=SECRET2;", sent[0].Header.Get("Cookie"))
		})
	}
}

func TestGetGroupAlbumUploadErrors(t *testing.T) {
	for data, want := range map[string]string{
		`{"code":-3000,"message":"登陆态信息错误","subcode":-3000,"loginUin":""}`: "code -3000",

		`{"detail_data":{"singledetail":[{},{},{},{},{},{"picdata":[]}]}}`: "no pictures",
		`{"detail_data":null}`:         "no pictures",
		`{"ret":-12102,"msg":"图片不存在"}`: "code -12102",
		`{}`:                           "no pictures",

		``:          "malformed",
		`undefined`: "malformed",
		`{"detail_data":{"singledetail":[{},{},{},{},{},{"picdata":[{"lloc":"a"`: "malformed",
		`"text"`: "no pictures",
		`{"detail_data":{"singledetail":{"5":{"picdata":"text"}}}}`:                  "without id",
		`{"detail_data":{"singledetail":{"5":{"picdata":[null]}}}}`:                  "without id",
		`{"detail_data":{"singledetail":{"5":{"picdata":[{"photourl":"text"},7]}}}}`: "without id",
	} {
		_, _, err := readAlbumUpload(t, albumPage(data))
		assert.ErrorContains(t, err, want, data)
	}

	_, _, err := readAlbumUpload(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("<html></html>"))}, nil
	})
	assert.ErrorContains(t, err, "without data")

	_, _, err = readAlbumUpload(t, func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") })
	assert.ErrorContains(t, err, "connection refused")

	_, sent, err := readAlbumUpload(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://example.com/"}}, Body: http.NoBody}, nil
	})
	assert.ErrorContains(t, err, "status 302")
	assert.Len(t, sent, 1, "the redirect must not be followed")

	_, err = (&QQClient{sig: &auth.SigInfo{}}).GetGroupAlbumUpload(1, "a", "1")
	assert.ErrorContains(t, err, "no qzone.qq.com login key")
}

// albumPic is a picture of an invented album, whose pictures are listed newest first.
type albumPic struct {
	ID       string              `json:"lloc"`
	Uploader int64               `json:"uploadUin"`
	Key      string              `json:"clientkey"`
	Time     int64               `json:"uUploadTime"`
	URLs     map[string]albumURL `json:"photourl"`
}

type albumURL struct {
	URL string `json:"url"`
}

// albumUpload returns the n pictures of an upload finished at the given time. QQ dates them one second apart.
func albumUpload(name string, uploader int64, key string, finished int64, n int) (pics []albumPic) {
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%s%d", name, i+1)
		pics = append(pics, albumPic{id, uploader, key, finished - int64(i), map[string]albumURL{"1": {"https://p/" + id}}})
	}
	return pics
}

func albumJSON(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

// albumServer answers like QQ: the page lists the first nine pictures of upload, the list request the pictures of
// album around the given one, at most perList on each side, unless list answers instead.
func albumServer(album, upload []albumPic, perList int, list roundTrip) roundTrip {
	return func(req *http.Request) (*http.Response, error) {
		if strings.HasPrefix(req.URL.Path, "/groupphoto/inqq/detail/") {
			page := upload
			if len(page) > 9 {
				page = page[:9]
			}
			return albumPage(fmt.Sprintf(`{"detail_data":{"singledetail":{"5":{"uploadnum":%d,"picdata":%s}}}}`, len(upload), albumJSON(page)))(req)
		}
		if list != nil {
			return list(req)
		}
		for i, pic := range album {
			if pic.ID == req.URL.Query().Get("curlloc") {
				from, to := i-perList, i+perList+1
				if from < 0 {
					from = 0
				}
				if to > len(album) {
					to = len(album)
				}
				return albumAnswer(fmt.Sprintf(`{"ret":0,"loginNick":"nick","data":{"index":%d,"indexInVec":%d,"photolist":%s}}`, i, i-from, albumJSON(album[from:to])))(req)
			}
		}
		return albumAnswer(`{"ret":-1,"msg":"nick"}`)(req)
	}
}

func albumAnswer(body string) roundTrip {
	return func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("X-Requested-With") != "XMLHttpRequest" { // without it QQ answers with the album's page
			body = "<!DOCTYPE html>"
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
}

func albumIDs(pics []albumPic) (ids []string) {
	for _, pic := range pics {
		ids = append(ids, pic.ID)
	}
	return ids
}

func TestGetGroupAlbumUploadBeyondThePage(t *testing.T) {
	const me, other = 111, 222
	join := func(parts ...[]albumPic) (album []albumPic) {
		for _, part := range parts {
			album = append(album, part...)
		}
		return album
	}
	// newestFirst merges uploads that overlap in time; of two pictures with the same time the one of a comes last.
	newestFirst := func(a, b []albumPic) (album []albumPic) {
		for len(a) > 0 && len(b) > 0 {
			if a[0].Time > b[0].Time {
				album, a = append(album, a[0]), a[1:]
			} else {
				album, b = append(album, b[0]), b[1:]
			}
		}
		return join(album, a, b)
	}
	without := func(pics []albumPic, i int) []albumPic { return join(pics[:i], pics[i+1:]) }

	newer, older := albumUpload("newer", other, "n", 2000, 20), albumUpload("older", other, "o", 500, 20)
	keyed, keyless := albumUpload("a", me, "a", 1000, 14), albumUpload("a", me, "", 1000, 14)
	large := albumUpload("a", me, "a", 1000, 74)
	for name, test := range map[string]struct {
		album, upload []albumPic
		perList       int
		want          int // items of upload
		lists         int
	}{
		"14 items":              {join(newer, keyed, older), keyed, 4, 14, 2},
		"14 items without key":  {join(newer, keyless, older), keyless, 4, 14, 2},
		"74 items":              {join(newer, large, older), large, 10, 74, 7},
		"last of the album":     {join(newer, keyless), keyless, 5, 14, 2},
		"more than the limit":   {join(newer, large, older), large, 5, 9 + 8*5, 8},
		"no more than uploaded": {join(keyed, older), keyed, 50, 14, 1},

		"next upload seconds later":                          {join(albumUpload("b", me, "b", 1015, 14), keyed, older), keyed, 50, 14, 1},
		"next upload overlaps":                               {newestFirst(keyed, albumUpload("b", me, "b", 1005, 16)), keyed, 3, 14, 4},
		"next upload overlaps, both without key":             {newestFirst(keyless, albumUpload("b", me, "", 1005, 16)), keyless, 3, 9, 1},
		"next upload overlaps, one without key":              {newestFirst(keyless, albumUpload("b", me, "b", 1005, 20)), keyless, 50, 14, 1},
		"next upload overlaps, same key":                     {newestFirst(keyed, albumUpload("b", me, "a", 1005, 16)), keyed, 50, 9, 1},
		"upload before it overlaps, same key":                {newestFirst(keyed, albumUpload("b", me, "a", 990, 10)), keyed, 50, 9, 1},
		"upload before it ends in its last second, same key": {newestFirst(keyed, albumUpload("b", me, "a", 987, 10)), keyed, 5, 9, 2},
		"upload before it ends a second earlier":             {join(keyless, albumUpload("b", me, "", 986, 14)), keyless, 50, 14, 1},
		"upload of another person overlaps":                  {newestFirst(keyless, albumUpload("b", other, "", 1005, 40)), keyless, 50, 14, 1},

		"item deleted":             {join(newer, without(keyed, 11), older), without(keyed, 11), 50, 13, 1},
		"item deleted without key": {join(newer, without(keyless, 11), older), without(keyless, 11), 50, 11, 1},
		"listed item deleted":      {join(newer, without(keyless, 4), older), without(keyless, 4), 50, 13, 1},
	} {
		t.Run(name, func(t *testing.T) {
			items, sent, warnings, err := readAlbumUploadLogged(t, albumServer(test.album, test.upload, test.perList, nil))
			require.NoError(t, err)
			var ids []string
			for _, item := range items {
				ids = append(ids, item.ID)
				assert.Equal(t, "https://p/"+item.ID, item.URL)
			}
			assert.Equal(t, albumIDs(test.upload)[:test.want], ids)
			assert.Equal(t, 1+test.lists, len(sent))
			if test.want == len(test.upload) {
				assert.Empty(t, warnings)
			} else {
				require.Len(t, warnings, 1)
				assert.Contains(t, warnings[0], `["lloc","uploadUin","clientkey","uUploadTime","photourl"]`)
			}
		})
	}

	_, sent, err := readAlbumUpload(t, albumServer(join(keyed, older), keyed, 50, nil))
	require.NoError(t, err)
	require.Len(t, sent, 2)
	assert.Equal(t, "h5.qzone.qq.com/groupphoto/inqq", sent[1].URL.Host+sent[1].URL.Path)
	assert.Equal(t, "albumid=V0album&cmd=qunGetPhotoListEx&curlloc=a9&format=json&g_tk=515888317&get_comment=0&inCharset=utf-8&left=1"+
		"&outCharset=utf-8&password=&qua=V1_AND_SQ_8.9.50_3898_YYB_D&qunid=123456&right=1&uin=10000", sent[1].URL.RawQuery)
	assert.Equal(t, sent[0].Header.Get("Cookie"), sent[1].Header.Get("Cookie"))
}

func TestGetGroupAlbumUploadKeepsWhatIsKnown(t *testing.T) {
	upload := albumUpload("a", 111, "a", 1000, 14)
	for name, test := range map[string]struct {
		list roundTrip
		want string // in the warning
	}{
		"refused":       {albumAnswer(`{"ret":-3000,"msg":"nick"}`), `code -3000, fields of the last list: [["ret","msg"],`},
		"page":          {albumAnswer("<!DOCTYPE html><title>nick</title>"), "malformed list"},
		"cut off":       {albumAnswer(`{"ret":0,"data":{"photolist":[{"lloc":"a9"`), "malformed list"},
		"no list":       {albumAnswer(`{"ret":0,"data":{"photos":[],"total":14}}`), `["photos","total"]`},
		"null":          {albumAnswer(`null`), "found 0 of 5"},
		"text":          {albumAnswer(`{"ret":0,"data":{"photolist":"nick"}}`), `["photolist"]`},
		"no pictures":   {albumAnswer(`{"ret":0,"data":{"photolist":[{"lloc":"a9"},null,7,"nick"]}}`), "found 0 of 5"},
		"other picture": {albumAnswer(`{"ret":0,"data":{"photolist":` + albumJSON(upload[9:]) + `}}`), "found 0 of 5"},
		"oldest first":  {albumAnswer(`{"ret":0,"data":{"photolist":` + albumJSON([]albumPic{upload[9], upload[8], upload[7]}) + `}}`), "found 0 of 5"},
		"no connection": {func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") }, "connection refused"},
		"redirect": {func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://example.com/"}}, Body: http.NoBody}, nil
		}, "status 302"},
	} {
		t.Run(name, func(t *testing.T) {
			items, sent, warnings, err := readAlbumUploadLogged(t, albumServer(nil, upload, 0, test.list))
			require.NoError(t, err)
			assert.Len(t, items, 9)
			assert.Len(t, sent, 2)
			require.Len(t, warnings, 1)
			assert.Contains(t, warnings[0], test.want)
		})
	}

	t.Run("refused later", func(t *testing.T) {
		lists := 0
		items, _, warnings, err := readAlbumUploadLogged(t, albumServer(nil, upload, 0, func(req *http.Request) (*http.Response, error) {
			if lists++; lists > 1 {
				return albumAnswer(`{"ret":-3000}`)(req)
			}
			return albumAnswer(`{"ret":0,"data":{"photolist":` + albumJSON(upload[8:12]) + `}}`)(req)
		}))
		require.NoError(t, err)
		assert.Len(t, items, 12)
		require.Len(t, warnings, 1)
		assert.Contains(t, warnings[0], "found 3 of 5")
	})
}
