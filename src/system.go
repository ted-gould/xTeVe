package src

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// Show Developer Information
func showDevInfo() {
	if System.Dev {
		fmt.Print("\033[31m")
		fmt.Println("* * * * * D E V   M O D E * * * * *")
		fmt.Println("Version: ", System.Version)
		fmt.Println("Build:   ", System.Build)
		fmt.Println("* * * * * * * * * * * * * * * * * *")
		fmt.Print("\033[0m")
		fmt.Println()
	}
}

// Create all System Folders
func createSystemFolders() (err error) {
	e := reflect.ValueOf(&System.Folder).Elem()

	for i := range e.NumField() {
		var folder, ok = e.Field(i).Interface().(string)
		if !ok {
			continue
		}
		err = os.MkdirAll(folder, 0755)
		if err != nil {
			return
		}
	}
	return
}

// Create all System Files
func createSystemFiles() (err error) {
	var debug string
	for _, file := range SystemFiles {
		var filename = getPlatformFile(System.Folder.Config + file)

		err = checkFile(filename)
		if err != nil {
			// File does not exist, will be created now
			err = saveMapToJSONFile(filename, make(map[string]any))
			if err != nil {
				return
			}
			debug = fmt.Sprintf("Create File:%s", filename)
			showDebug(debug, 1)
		}

		switch file {
		case "authentication.json":
			System.File.Authentication = filename
		case "pms.json":
			System.File.PMS = filename
		case "settings.json":
			System.File.Settings = filename
		case "xepg.json":
			System.File.XEPG = filename
		case "urls.json":
			System.File.URLS = filename
		}
	}
	return
}

// Load Settings and set Default Values (xTeVe)
func loadSettings() (settings SettingsStruct, err error) {
	settingsMap, err := loadJSONFileToMap(System.File.Settings)
	if err != nil {
		return
	}

	// Set Deafult Values
	var defaults = make(map[string]any)
	var dataMap = make(map[string]any)

	dataMap["xmltv"] = make(map[string]any)
	dataMap["m3u"] = make(map[string]any)
	dataMap["hdhr"] = make(map[string]any)

	defaults["authentication.api"] = false
	defaults["authentication.m3u"] = false
	defaults["authentication.pms"] = false
	defaults["authentication.web"] = false
	defaults["authentication.xml"] = false
	defaults["backup.keep"] = 10
	defaults["backup.path"] = System.Folder.Backup
	defaults["buffer.size.kb"] = 1024
	defaults["buffer.timeout"] = 500
	defaults["buffer.segments"] = 3
	defaults["buffer.client.timeout"] = 60000
	defaults["buffer"] = "-"
	defaults["blockPrivateNetworks"] = false
	defaults["cache.images"] = false
	defaults["clearXMLTVCache"] = false
	defaults["defaultMissingEPG"] = "-"
	defaults["disallowURLDuplicates"] = false
	defaults["enableMappedChannels"] = false
	defaults["epgSource"] = "PMS"
	defaults["files.update"] = true
	defaults["files"] = dataMap
	defaults["filter"] = make(map[string]any)
	defaults["hostIP"] = "" // Will be set in resolveHostIP()
	defaults["hostName"] = ""
	defaults["language"] = "en"
	defaults["log.entries.ram"] = 500
	defaults["m3u8.adaptive.bandwidth.mbps"] = 10
	defaults["mapping.first.channel"] = 1000
	defaults["port"] = "34400"
	defaults["ssdp"] = true
	defaults["storeBufferInRAM"] = false
	defaults["temp.path"] = System.Folder.Temp
	defaults["tlsMode"] = false
	defaults["tuner"] = 1
	defaults["udpxy"] = ""
	defaults["update"] = []string{"0000"}
	defaults["user.agent"] = System.Name
	var uuid string
	uuid, err = createUUID()
	if err != nil {
		return
	}
	defaults["uuid"] = uuid
	defaults["version"] = System.DBVersion
	defaults["xepg.replace.missing.images"] = true
	defaults["xteveAutoUpdate"] = true
	defaults["stream.retry.enabled"] = true
	defaults["stream.max.retries"] = 5
	defaults["stream.retry.delay"] = 100

	// Set Default Values
	for key, value := range defaults {
		if _, ok := settingsMap[key]; !ok {
			settingsMap[key] = value
		}
	}

	err = bindToStruct(settingsMap, &settings)
	if err != nil {
		return
	}

	// Adopt the settings from the Flags
	if len(System.Flag.Port) > 0 {
		settings.Port = System.Flag.Port
	}

	// Override BufferClientTimeout from environment variable if set
	if envVal := os.Getenv("XTEVE_BUFFER_CLIENT_TIMEOUT"); envVal != "" {
		if val, err := strconv.ParseFloat(envVal, 64); err == nil {
			settings.BufferClientTimeout = val
		}
	}

	// Initialze virutal filesystem for the Buffer
	initBufferVFS(settings.StoreBufferInRAM)

	settings.TempPath = getValidTempDir(settings.TempPath)

	err = saveSettings(settings)
	return
}

// Save Settings (xTeVe)
func saveSettings(settings SettingsStruct) (err error) {
	if settings.BackupKeep == 0 {
		settings.BackupKeep = 10
	}

	if len(settings.BackupPath) == 0 {
		settings.BackupPath = System.Folder.Backup
	}

	if settings.BufferTimeout < 0 {
		settings.BufferTimeout = 0
	}

	if settings.BufferSegments < 1 {
		settings.BufferSegments = 1
	}

	if System.Dev {
		Settings.UUID = "2019-01-DEV-xTeVe!"
	}

	System.Folder.Temp = getValidTempDir(settings.TempPath + settings.UUID)

	err = writeByteToFile(System.File.Settings, []byte(mapToJSON(settings)))
	if err != nil {
		return
	}

	Settings = settings

	setDeviceID()
	return
}

// setConfiguredDomain sets the address xTeVe advertises in shared and stored
// output (the M3U file, image cache and logo URLs), from the configured host
// name or IP. Never call it with a value from a request: the Host header is
// chosen by the client, and System.Domain is shared by all clients.
func setConfiguredDomain(domain string) {
	System.Domain = domain

	if Settings.TLSMode {
		System.ServerProtocol.API = "https"
		System.ServerProtocol.DVR = "https"
		System.ServerProtocol.M3U = "https"
		System.ServerProtocol.WEB = "https"
		System.ServerProtocol.XML = "https"
	}
}

// requestDomain returns the address to advertise in the response to r: the
// host the client used to reach xTeVe, so that each client gets URLs that work
// from where it is (e.g. via a Docker host or reverse proxy), or the
// configured address if the Host header is not a well-formed host[:port].
// The result must only be used for the response to r, never stored.
func requestDomain(r *http.Request) string {
	if validRequestHost(r.Host) {
		return r.Host
	}
	return System.Domain
}

// validRequestHost reports whether hostport is a DNS name, IPv4 address or
// bracketed IPv6 address, with an optional port.
func validRequestHost(hostport string) bool {
	host, port := hostport, ""
	if strings.HasPrefix(hostport, "[") && strings.HasSuffix(hostport, "]") {
		host = hostport[1 : len(hostport)-1]
		if !strings.Contains(host, ":") {
			return false
		}
	} else if strings.Contains(hostport, ":") {
		var err error
		host, port, err = net.SplitHostPort(hostport)
		if err != nil {
			return false
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return false
		}
	}

	if ip := net.ParseIP(host); ip != nil {
		// An unbracketed IPv6 address cannot be followed by a port.
		return !strings.Contains(host, ":") || strings.HasPrefix(hostport, "[")
	}
	return validDNSName(host)
}

func validDNSName(name string) bool {
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// webAddresses returns the DVR, M3U and XMLTV addresses shown in the web UI
// for a client that reached xTeVe at domain.
func webAddresses(domain string) (dvr, m3u, xml string) {
	switch Settings.AuthenticationPMS {
	case true:
		dvr = "username:password@" + domain
	case false:
		dvr = domain
	}

	if Settings.EpgSource != "XEPG" {
		return dvr, getErrMsg(2106), getErrMsg(2106)
	}

	switch Settings.AuthenticationM3U {
	case true:
		m3u = System.ServerProtocol.M3U + "://" + domain + "/m3u/xteve.m3u?username=xxx&password=yyy\n(Specific groups: [http://...&group-title=foo,bar])"
	case false:
		m3u = System.ServerProtocol.M3U + "://" + domain + "/m3u/xteve.m3u     (Specific groups: [http://...?group-title=foo,bar])"
	}

	switch Settings.AuthenticationXML {
	case true:
		xml = System.ServerProtocol.XML + "://" + domain + "/xmltv/xteve.xml?username=xxx&password=yyy"
	case false:
		xml = System.ServerProtocol.XML + "://" + domain + "/xmltv/xteve.xml"
	}
	return dvr, m3u, xml
}

// Generate UUID
func createUUID() (uuid string, err error) {
	var part1, part2 string
	part1, err = randomString(4)
	if err != nil {
		return
	}
	part2, err = randomString(6)
	if err != nil {
		return
	}
	uuid = time.Now().Format("2006-01") + "-" + part1 + "-" + part2
	return
}

// Generate Unique Device ID for Plex
func setDeviceID() {
	var id = Settings.UUID

	switch Settings.Tuner {
	case 1:
		System.DeviceID = id
	default:
		System.DeviceID = fmt.Sprintf("%s:%d", id, Settings.Tuner)
	}
}

// Convert Provider Streaming URL to xTeVe Streaming URL
// domain is the address to advertise; see requestDomain and System.Domain.
func createStreamingURL(domain, streamingType, playlistID, channelNumber, channelName, url string) (streamingURL string, err error) {
	var streamInfo StreamInfo
	var serverProtocol string

	if len(Data.Cache.StreamingURLS) == 0 {
		Data.Cache.StreamingURLS = make(map[string]StreamInfo)
	}

	urlID, err := getMD5(fmt.Sprintf("%s-%s", playlistID, url))
	if err != nil {
		return "", err
	}

	if s, ok := Data.Cache.StreamingURLS[urlID]; ok {
		streamInfo = s
	} else {
		streamInfo.URL = url
		streamInfo.Name = channelName
		streamInfo.PlaylistID = playlistID
		streamInfo.ChannelNumber = channelNumber
		streamInfo.URLid = urlID

		Data.Cache.StreamingURLS[urlID] = streamInfo
	}

	switch streamingType {
	case "DVR":
		serverProtocol = System.ServerProtocol.DVR
	case "M3U":
		serverProtocol = System.ServerProtocol.M3U
	}

	streamingURL = fmt.Sprintf("%s://%s/stream/%s", serverProtocol, domain, streamInfo.URLid)
	return
}

func getStreamInfo(urlID string) (streamInfo StreamInfo, err error) {
	if len(Data.Cache.StreamingURLS) == 0 {
		tmp, err := loadJSONFileToMap(System.File.URLS)
		if err != nil {
			return streamInfo, err
		}

		err = bindToStruct(tmp, &Data.Cache.StreamingURLS)
		if err != nil {
			return streamInfo, err
		}
	}

	if s, ok := Data.Cache.StreamingURLS[urlID]; ok {
		streamInfo = s
		streamInfo.URL = strings.Trim(streamInfo.URL, "\r\n")
	} else {
		err = errors.New("streaming error")
	}
	return
}
