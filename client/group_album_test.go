package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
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
func readAlbumUpload(t *testing.T, answer roundTrip) (upload *GroupAlbumUpload, sent []*http.Request, err error) {
	upload, sent, _, err = readAlbumUploadLogged(t, answer)
	return upload, sent, err
}

func readAlbumUploadLogged(t *testing.T, answer roundTrip) (upload *GroupAlbumUpload, sent []*http.Request, warnings []string, err error) {
	transport := utils.Client.Transport
	defer func() { utils.Client.Transport = transport }()
	utils.Client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		sent = append(sent, req)
		return answer(req)
	})
	log := &albumLog{}
	c := &QQClient{Uin: 10000, logger: log, sig: &auth.SigInfo{SKey: []byte("SECRET1"), PsKeyMap: map[string][]byte{"qzone.qq.com": []byte("SECRET2")}}}
	c.zone.Store(&zoneLogin{})
	upload, err = c.GetGroupAlbumUpload(123456, "V0album", "2147483669")
	if err != nil {
		assert.Nil(t, upload)
		for _, private := range []string{"SECRET", "groupphoto", "V0album", "123456"} {
			assert.NotContains(t, err.Error(), private)
		}
	}
	for _, warning := range log.warnings {
		for _, private := range []string{"SECRET", "groupphoto", "V0album", "123456", "g_tk", "https://", "nick", "\n"} {
			assert.NotContains(t, warning, private)
		}
	}
	return upload, sent, log.warnings, err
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
	want := `{"count":6,"items":[
		{"id":"original","type":"image","url":"https://p/0"},
		{"id":"large","type":"image","url":"https://p/1"},
		{"id":"small","type":"image","url":"http://p/11"},
		{"id":"video","type":"video","url":"https://v/3"},
		{"id":"short","type":"video","url":"https://v/1"},
		{"id":"encoding","type":"video","url":""}]}`
	for name, detail := range map[string]string{
		"list":   `[{},{},{},{},{"summary":"};</script>"},{"picdata":` + pictures + `}]`,
		"object": `{"5":{"picdata":` + pictures + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			upload, sent, err := readAlbumUpload(t, albumPage(`{"detail_data":{"singledetail":`+detail+`},"loginUin":10000}`))
			require.NoError(t, err)
			got, err := json.Marshal(upload)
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
		`{"code":-3000,"message":"登陆态信息错误","subcode":-3000,"loginUin":""}`: "login not renewed, connection to QQ lost", // these clients are not online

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

// albumPic is a picture of an invented album.
type albumPic struct {
	ID    string              `json:"lloc,omitempty"`
	Param map[string]string   `json:"busi_param,omitempty"` // 21 is the number of the upload
	URLs  map[string]albumURL `json:"photourl"`
}

type albumURL struct {
	URL string `json:"url"`
}

// albumOf returns the pictures of an album in its order, newest first. Each letter is a picture, equal letters are one upload,
// and the pictures of an upload are numbered: a1, a2. The tests read the upload a.
func albumOf(letters string) (pics []albumPic) {
	number, counts := map[rune]string{'a': "2147483669", 'b': "2147483670", 'c': "2147483671"}, map[rune]int{}
	for _, letter := range letters {
		counts[letter]++
		id := fmt.Sprintf("%c%d", letter, counts[letter])
		pics = append(pics, albumPic{id, map[string]string{"2": id, "21": number[letter]}, map[string]albumURL{"1": {"https://p/" + id}}})
	}
	return pics
}

// uploadOf returns the pictures of the upload a.
func uploadOf(album []albumPic) (upload []albumPic) {
	for _, pic := range album {
		if strings.HasPrefix(pic.ID, "a") {
			upload = append(upload, pic)
		}
	}
	return upload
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
	r := strings.Repeat
	// The order in which QQ lists real uploads that one person made at the same time: 74 and 74, 100 and 6.
	alike := r("a", 25) + "babaabbaababbabaabababababbabaabbaababababbabaababbabaabbabaababababbababaababbaababababababababba" + r("b", 25)
	small := r("c", 15) + "acac" + r("a", 50) + "baababbabaab" + r("a", 42) + r("c", 28)
	exchanged := strings.NewReplacer("a", "b", "b", "a").Replace
	swapped := func(album []albumPic, i int) []albumPic {
		album[i], album[i+1] = album[i+1], album[i]
		return album
	}
	unnumbered := func(album []albumPic, ids ...string) []albumPic {
		for i, pic := range album {
			for _, id := range ids {
				if id == pic.ID {
					album[i].Param = nil
				}
			}
		}
		return album
	}

	for name, test := range map[string]struct {
		album   []albumPic
		perList int
		want    int // items of the upload
		lists   int
	}{
		"14 items":            {albumOf(r("b", 20) + r("a", 14) + r("c", 20)), 4, 14, 2},
		"74 items":            {albumOf(r("b", 20) + r("a", 74) + r("c", 20)), 10, 74, 7},
		"358 items":           {albumOf(r("a", 358) + r("c", 50)), 34, 358, 11},
		"more than the limit": {albumOf(r("a", 250) + r("c", 50)), 10, 9, 24},
		"last of the album":   {albumOf(r("b", 20) + r("a", 14)), 5, 14, 1},

		"74 mixed with 74":              {albumOf(alike), 34, 74, 4},
		"the other 74":                  {albumOf(exchanged(alike)), 34, 74, 4},
		"100 around 6":                  {albumOf(small), 34, 100, 3},
		"14 between hundreds of others": {albumOf(r("a", 9) + r("bc", 100) + r("a", 5)), 34, 14, 7},
		"tenth before ninth":            {swapped(albumOf(r("a", 14)+r("c", 20)), 8), 34, 14, 1},

		"one without number": {unnumbered(albumOf(r("a", 14)+r("c", 20)), "a12"), 10, 9, 4},
		"no numbers":         {unnumbered(albumOf(r("a", 11)+r("c", 20)), "a9", "a10", "a11"), 34, 9, 2},
	} {
		t.Run(name, func(t *testing.T) {
			whole := uploadOf(test.album)
			page := append([]albumPic(nil), whole...)
			sort.SliceStable(page, func(i, j int) bool { return len(page[i].ID) < len(page[j].ID) }) // a10 comes after a9
			upload, sent, warnings, err := readAlbumUploadLogged(t, albumServer(test.album, page, test.perList, nil))
			require.NoError(t, err)
			assert.Equal(t, len(whole), upload.Count)
			var ids []string
			for _, item := range upload.Items {
				ids = append(ids, item.ID)
				assert.Equal(t, "https://p/"+item.ID, item.URL)
			}
			assert.Equal(t, albumIDs(page)[:test.want], ids)
			assert.Equal(t, 1+test.lists, len(sent))
			if test.want == len(whole) {
				assert.Empty(t, warnings)
			} else {
				require.Len(t, warnings, 1)
				assert.Contains(t, warnings[0], `["lloc",`)
			}
		})
	}

	album := albumOf(r("a", 14))
	_, sent, err := readAlbumUpload(t, albumServer(album, album, 50, nil))
	require.NoError(t, err)
	require.Len(t, sent, 2)
	assert.Equal(t, "h5.qzone.qq.com/groupphoto/inqq", sent[1].URL.Host+sent[1].URL.Path)
	assert.Equal(t, "albumid=V0album&cmd=qunGetPhotoListEx&curlloc=a9&format=json&g_tk=515888317&get_comment=0&inCharset=utf-8&left=1"+
		"&outCharset=utf-8&password=&qua=V1_AND_SQ_8.9.50_3898_YYB_D&qunid=123456&right=1&uin=10000", sent[1].URL.RawQuery)
	assert.Equal(t, sent[0].Header.Get("Cookie"), sent[1].Header.Get("Cookie"))
}

func TestGetGroupAlbumUploadKeepsWhatIsKnown(t *testing.T) {
	upload := albumOf(strings.Repeat("a", 14))
	for name, test := range map[string]struct {
		list roundTrip
		want string // in the warning
	}{
		"refused":       {albumAnswer(`{"ret":-3000,"msg":"nick"}`), `connection to QQ lost, fields of the last list: [["ret","msg"],`},
		"page":          {albumAnswer("<!DOCTYPE html><title>nick</title>"), "malformed list"},
		"cut off":       {albumAnswer(`{"ret":0,"data":{"photolist":[{"lloc":"a9"`), "malformed list"},
		"no list":       {albumAnswer(`{"ret":0,"data":{"photos":[],"total":14}}`), `["photos","total"]`},
		"null":          {albumAnswer(`null`), "got 0 of the 5 further items"},
		"text":          {albumAnswer(`{"ret":0,"data":{"photolist":"nick"}}`), `["photolist"]`},
		"no pictures":   {albumAnswer(`{"ret":0,"data":{"photolist":[{"lloc":"a9"},null,7,"nick"]}}`), "got 0 of the 5 further items"},
		"no connection": {func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") }, "connection refused"},
		"redirect": {func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://example.com/"}}, Body: http.NoBody}, nil
		}, "status 302"},
	} {
		t.Run(name, func(t *testing.T) {
			known, sent, warnings, err := readAlbumUploadLogged(t, albumServer(nil, upload, 0, test.list))
			require.NoError(t, err)
			assert.Len(t, known.Items, 9)
			assert.Equal(t, 14, known.Count)
			assert.Len(t, sent, 2)
			require.Len(t, warnings, 1)
			assert.Contains(t, warnings[0], test.want)
		})
	}

	unnamed := append([]albumPic{upload[8], {Param: upload[8].Param}}, upload[10:]...)
	for name, test := range map[string]struct {
		first  []albumPic
		second string
		lists  int
		want   string // in the warning
	}{
		"refused later":                  {upload[8:12], `{"ret":-3000}`, 2, "got 3 of the 5 further items of an upload from 1 lists, error: group album: login not renewed, connection to QQ lost"},
		"only other pictures":            {albumOf("bbb"), `{"ret":0,"data":{"photolist":` + albumJSON(albumOf("bbb")) + `}}`, 2, "got 0 of the 5 further items"},
		"one of the pictures without id": {unnamed, "", 1, "picture without id"},
	} {
		t.Run(name, func(t *testing.T) {
			lists := 0
			known, _, warnings, err := readAlbumUploadLogged(t, albumServer(nil, upload, 0, func(req *http.Request) (*http.Response, error) {
				if lists++; lists > 1 {
					return albumAnswer(test.second)(req)
				}
				return albumAnswer(`{"ret":0,"data":{"photolist":` + albumJSON(test.first) + `}}`)(req)
			}))
			require.NoError(t, err)
			assert.Len(t, known.Items, 9)
			assert.Equal(t, 14, known.Count)
			assert.Equal(t, test.lists, lists)
			require.Len(t, warnings, 1)
			assert.Contains(t, warnings[0], test.want)
		})
	}
}
