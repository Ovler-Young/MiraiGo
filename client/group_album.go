package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Ovler-Young/MiraiGo/utils"
)

// GroupAlbumItem 群相册一次上传中的一张图片或一个视频
type GroupAlbumItem struct {
	ID   string `json:"id"`
	Type string `json:"type"` // image 或 video
	URL  string `json:"url"`  // 可用的最大尺寸, QQ 未给出地址时为空
}

// GetGroupAlbumUpload 读取群相册卡片指向的页面, 按相册顺序返回这次上传的图片和视频, 页面最多列出前 9 项.
// 请求带有登录凭据, 因此不跟随重定向, 所有错误都不携带凭据与地址.
func (c *QQClient) GetGroupAlbumUpload(groupCode int64, albumID, batchID string) ([]*GroupAlbumItem, error) {
	if _, ok := c.sig.PsKeyMap["qzone.qq.com"]; !ok {
		return nil, errors.New("group album: no qzone.qq.com login key")
	}
	upload := fmt.Sprintf("https://mobile.qzone.qq.com/photo/group/batch?i=%s&u=%d&p=%s&a=422&v=2&cmd=2",
		url.QueryEscape(albumID), groupCode, url.QueryEscape(batchID))
	req, err := http.NewRequest(http.MethodGet, "https://h5.qzone.qq.com/groupphoto/inqq/detail/"+url.QueryEscape(upload)+"/groupphoto?_wv=3&_proxy=1", nil)
	if err != nil {
		return nil, errors.New("group album: build request failed")
	}
	req.Header.Set("Cookie", c.getCookiesWithDomain("qzone.qq.com"))
	// 页面从 User-Agent 读取 QQ 版本, 读不到时按 6.2.0 处理
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 12) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Mobile Safari/537.36 V1_AND_SQ_8.9.50_3898_YYB_D QQ/8.9.50.10650 NetType/WIFI")
	client := http.Client{
		Transport:     utils.Client.Transport,
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("group album: request failed: %w", errors.Unwrap(err)) // 外层的 *url.Error 含地址
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("group album: unexpected status %d", resp.StatusCode)
	}
	page, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("group album: read response failed: %w", err)
	}
	return parseGroupAlbumUpload(page)
}

// parseGroupAlbumUpload 解析页面内嵌的 window.syncData, 字段含义取自该页面的脚本
func parseGroupAlbumUpload(page []byte) ([]*GroupAlbumItem, error) {
	_, script, ok := bytes.Cut(page, []byte("window.syncData = "))
	if !ok {
		return nil, errors.New("group album: page without data")
	}
	var data json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(script)).Decode(&data); err != nil {
		return nil, fmt.Errorf("group album: malformed data: %w", err)
	}
	for _, code := range gjson.GetManyBytes(data, "code", "ret") { // 未登录时为 code, 上传已被删除时为 ret
		if code.Int() != 0 {
			return nil, fmt.Errorf("group album: refused with code %d", code.Int())
		}
	}
	var items []*GroupAlbumItem
	for _, pic := range gjson.GetBytes(data, "detail_data.singledetail.5.picdata").Array() {
		item := &GroupAlbumItem{ID: pic.Get("lloc").String(), Type: "image"}
		if item.ID == "" {
			return nil, errors.New("group album: picture without id")
		}
		// 0 为原图, 1 为大图. 没有 origin_size 的原图不一定能加载
		sizes := []string{"photourl.1.url", "photourl.0.url", "photourl.11.url"}
		if pic.Get("origin_size").Int() > 0 {
			sizes = []string{"photourl.0.url", "photourl.1.url", "photourl.11.url"}
		}
		if pic.Get("videoflag").Int() == 1 {
			item.Type = "video"
			sizes = []string{"videodata.videourls.3.url", "videodata.videourl"} // 3 为原画
		}
		for _, size := range sizes {
			if item.URL = pic.Get(size).String(); item.URL != "" {
				break
			}
		}
		if strings.HasPrefix(item.URL, "//") {
			item.URL = "https:" + item.URL
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return nil, errors.New("group album: no pictures in the answer")
	}
	return items, nil
}
