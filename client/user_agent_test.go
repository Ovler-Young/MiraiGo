package client

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Ovler-Young/MiraiGo/utils"
)

// The first two requests of a start leave before UseDevice, one while the device file is read and one with the new client.
func TestFirstRequestsNameTheDevice(t *testing.T) {
	transport, standard, app := utils.Client.Transport, http.DefaultTransport, utils.AppUserAgent
	defer func() { utils.Client.Transport, http.DefaultTransport, utils.AppUserAgent = transport, standard, app }()
	sent := map[string]string{}
	record := roundTrip(func(req *http.Request) (*http.Response, error) {
		sent[req.URL.Host] = req.UserAgent()
		return nil, errors.New("offline")
	})
	utils.Client.Transport, http.DefaultTransport = record, record

	require.NoError(t, new(DeviceInfo).ReadJson([]byte(`{"model":"Phone 1","finger_print":"brand/product/device:10/ID.001/7:user/release-keys","protocol":6,"version":{"release":"10"}}`)))
	NewClientEmpty()

	const device = "Dalvik/2.1.0 (Linux; U; Android 10; Phone 1 Build/ID.001)"
	assert.Equal(t, map[string]string{"snowflake.qq.com": device, "keyrotate.qq.com": device}, sent)
}
