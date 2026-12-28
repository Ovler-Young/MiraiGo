package client

import (
	"bytes"
	"context"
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

// GroupAlbumUpload 群相册的一次上传
type GroupAlbumUpload struct {
	Items []*GroupAlbumItem `json:"items"`
	Count int               `json:"count"` // QQ 给出的总项数, 大于 Items 的长度时其余各项未能确定
}

// groupAlbumMaxLists 限制为补齐一次上传而请求相册列表的次数. QQ 每次给出其后的 34 张左右, 混有其他上传时也够几百张
const groupAlbumMaxLists = 24

// GetGroupAlbumUpload 按相册顺序返回群相册卡片所指的一次上传的图片和视频.
// 卡片指向的页面最多列出前 9 项, 其余的从相册列表中补齐. 不能确定其余各项时只返回页面列出的项, 并记入日志.
func (c *QQClient) GetGroupAlbumUpload(groupCode int64, albumID, batchID string) (*GroupAlbumUpload, error) {
	if !c.hasZoneKey() {
		return nil, errors.New("group album: no qzone.qq.com login key")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	upload := fmt.Sprintf("https://mobile.qzone.qq.com/photo/group/batch?i=%s&u=%d&p=%s&a=422&v=2&cmd=2",
		url.QueryEscape(albumID), groupCode, url.QueryEscape(batchID))
	var album gjson.Result
	err := c.askZone(ctx, "group album", func(ctx context.Context) (bool, error) {
		page, err := c.getGroupAlbum(ctx, "/detail/"+url.QueryEscape(upload)+"/groupphoto?_wv=3&_proxy=1", false)
		if err == nil {
			album, err = parseGroupAlbumPage(page)
		}
		return album.Exists(), err
	})
	if err != nil {
		return nil, err
	}
	pics := album.Get("picdata").Array()
	items, err := parseGroupAlbumItems(pics)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, errors.New("group album: no pictures in the answer")
	}
	count := int(album.Get("uploadnum").Int())
	if count <= len(items) {
		return &GroupAlbumUpload{items, len(items)}, nil
	}
	return &GroupAlbumUpload{append(items, c.restOfGroupAlbumUpload(ctx, groupCode, albumID, batchID, items, count-len(items))...), count}, nil
}

// restOfGroupAlbumUpload 从相册列表中取出 items 之外的 missing 项. 列表中的每一项都带有所属上传的编号 batchID, 同一个人的几次上传混在一起时也能分清.
// 不能取齐时返回空, 不返回一部分
func (c *QQClient) restOfGroupAlbumUpload(ctx context.Context, groupCode int64, albumID, batchID string, items []*GroupAlbumItem, missing int) []*GroupAlbumItem {
	var (
		answer gjson.Result
		found  []gjson.Result
		err    error
		lists  int
	)
	lastID, listed := items[len(items)-1].ID, map[string]bool{}
	for _, item := range items {
		listed[item.ID] = true
	}
	for more := true; more && len(found) < missing && lists < groupAlbumMaxLists; lists++ {
		if answer, err = c.getGroupAlbumList(ctx, groupCode, albumID, lastID); err != nil {
			break
		}
		curID := lastID
		for _, pic := range answer.Get("data.photolist").Array() {
			lastID = pic.Get("lloc").String()
			if pic.Get("busi_param.21").String() == batchID && !listed[lastID] {
				listed[lastID] = true
				found = append(found, pic)
			}
		}
		more = lastID != curID && lastID != "" // 没有更后面的图片时相册到此为止
	}
	if len(found) >= missing {
		if items, err = parseGroupAlbumItems(found); err == nil {
			return items
		}
	}
	// 只记录字段名, 回答的内容含有地址和个人信息
	c.warning("group album: got %d of the %d further items of an upload from %d lists, error: %v, fields of the last list: %s",
		len(found), missing, lists, err, answer.Get("[@this.@keys,data.@keys,data.photolist.0.@keys]").Raw)
	return nil
}

// getGroupAlbumList 请求相册中 curID 前后的图片, 参数与页面的大图浏览器相同
func (c *QQClient) getGroupAlbumList(ctx context.Context, groupCode int64, albumID, curID string) (answer gjson.Result, err error) {
	query := url.Values{}
	query.Set("cmd", "qunGetPhotoListEx")
	query.Set("qunid", fmt.Sprint(groupCode))
	query.Set("albumid", albumID)
	query.Set("curlloc", curID)
	query.Set("left", "1")
	query.Set("right", "1")
	query.Set("password", "")
	query.Set("get_comment", "0")
	query.Set("uin", fmt.Sprint(c.Uin))
	query.Set("qua", utils.WebViewQua)
	query.Set("format", "json")
	query.Set("inCharset", "utf-8")
	query.Set("outCharset", "utf-8")
	err = c.askZone(ctx, "group album", func(ctx context.Context) (bool, error) {
		query.Set("g_tk", fmt.Sprint(c.getGtk("qzone.qq.com")))
		body, err := c.getGroupAlbum(ctx, "?"+query.Encode(), true)
		if err != nil {
			return false, err
		}
		if !gjson.ValidBytes(body) {
			return false, errors.New("group album: malformed list")
		}
		answer = gjson.ParseBytes(body)
		return answer.Get("data.photolist").Exists(), groupAlbumRefusal(body)
	})
	return answer, err
}

// getGroupAlbum 读取群相册网页的一个地址. ajax 为 true 时 QQ 返回 JSON, 否则返回页面.
// 请求带有登录凭据, 因此不跟随重定向, 所有错误都不携带凭据与地址.
func (c *QQClient) getGroupAlbum(ctx context.Context, address string, ajax bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://h5.qzone.qq.com/groupphoto/inqq"+address, nil)
	if err != nil {
		return nil, errors.New("group album: build request failed")
	}
	req.Header.Set("Cookie", c.getCookiesWithDomain("qzone.qq.com"))
	req.Header.Set("User-Agent", utils.WebViewUserAgent)
	if ajax {
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
	}
	client := http.Client{
		Transport:     utils.Client.Transport,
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
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("group album: read response failed: %w", err)
	}
	return body, nil
}

// parseGroupAlbumPage 从页面内嵌的 window.syncData 中取出相册节点, 字段含义取自该页面的脚本
func parseGroupAlbumPage(page []byte) (gjson.Result, error) {
	_, script, ok := bytes.Cut(page, []byte("window.syncData = "))
	if !ok {
		return gjson.Result{}, errors.New("group album: page without data")
	}
	var data json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(script)).Decode(&data); err != nil {
		return gjson.Result{}, fmt.Errorf("group album: malformed data: %w", err)
	}
	return gjson.GetBytes(data, "detail_data.singledetail.5"), groupAlbumRefusal(data)
}

func groupAlbumRefusal(data []byte) error {
	for _, code := range gjson.GetManyBytes(data, "code", "ret") { // 页面在未登录时用 code, 其余情况用 ret
		if code.Int() == -3000 { // 未登录, 其余的 code 与登录无关
			return fmt.Errorf("group album: %w", zoneRefusal(code.Int()))
		}
		if code.Int() != 0 {
			return fmt.Errorf("group album: refused with code %d", code.Int())
		}
	}
	return nil
}

func parseGroupAlbumItems(pics []gjson.Result) ([]*GroupAlbumItem, error) {
	var items []*GroupAlbumItem
	for _, pic := range pics {
		item := &GroupAlbumItem{ID: pic.Get("lloc").String(), Type: "image"}
		if item.ID == "" {
			return items, errors.New("group album: picture without id")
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
	return items, nil
}
