package client

import (
	"encoding/json"
	"errors"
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

// readAlbumUpload lets answer play the web server and returns the requests that reached it.
func readAlbumUpload(t *testing.T, answer roundTrip) (items []*GroupAlbumItem, sent []*http.Request, err error) {
	transport := utils.Client.Transport
	defer func() { utils.Client.Transport = transport }()
	utils.Client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		sent = append(sent, req)
		return answer(req)
	})
	c := &QQClient{Uin: 10000, sig: &auth.SigInfo{SKey: []byte("SECRET1"), PsKeyMap: map[string][]byte{"qzone.qq.com": []byte("SECRET2")}}}
	items, err = c.GetGroupAlbumUpload(123456, "V0album", "2147483669")
	if err != nil {
		assert.Empty(t, items)
		for _, private := range []string{"SECRET", "groupphoto", "V0album", "123456"} {
			assert.NotContains(t, err.Error(), private)
		}
	}
	return items, sent, err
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
