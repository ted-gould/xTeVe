package src

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	m3u "xteve/src/internal/m3u-parser"
)

// fileType: Which File Type should be updated (m3u, hdhr, xml) | fileID: Update a specific File (Provider ID)
func getProviderData(ctx context.Context, fileType, fileID string) (err error) {
	var fileExtension, serverFileName string
	var body = make([]byte, 0)
	// var newProvider = false // Removed: Ineffectual assignment
	var dataMap = make(map[string]any)

	var saveDateFromProvider = func(fileSource, serverFileName, id string, body []byte) (err error) {
		var data = make(map[string]any)

		if value, ok := dataMap[id].(map[string]any); ok {
			data = value
		} else {
			data["id.provider"] = id
			dataMap[id] = data
		}

		// Default keys for the Provider Data
		var keys = []string{"name", "description", "type", "file." + System.AppName, "file.source", "tuner", "last.update", "compatibility", "counter.error", "counter.download", "provider.availability"}

		for _, key := range keys {
			if _, ok := data[key]; !ok {
				switch key {
				case "name":
					data[key] = serverFileName
				case "description":
					data[key] = ""
				case "type":
					data[key] = fileType
				case "file." + System.AppName:
					data[key] = id + fileExtension
				case "file.source":
					data[key] = fileSource
				case "last.update":
					data[key] = time.Now().Format("2006-01-02 15:04:05")
				case "tuner":
					if fileType == "m3u" || fileType == "hdhr" {
						if _, ok := data[key].(float64); !ok {
							data[key] = 1
						}
					}
				case "compatibility":
					data[key] = make(map[string]any)
				case "counter.download":
					data[key] = 0.0
				case "counter.error":
					data[key] = 0.0
				case "provider.availability":
					data[key] = 100
				}
			}
		}

		if _, ok := data["id.provider"]; !ok {
			data["id.provider"] = id
		}

		// Extract File
		body, err = extractGZIP(body, fileSource)
		if err != nil {
			ShowError(err, 000)
			return
		}

		// Check Data
		showInfo("Check File:" + redactSource(fileSource))
		switch fileType {
		case "m3u":
			_, err = m3u.MakeInterfaceFromM3U(body)
		case "hdhr":
			_, err = jsonToInterface(string(body))
		case "xmltv":
			err = checkXMLCompatibility(id, body)
		}

		if err != nil {
			return
		}

		var filePath string
		if f, ok := data["file."+System.AppName].(string); ok {
			filePath = System.Folder.Data + f
		} else {
			return fmt.Errorf("invalid file path in provider data")
		}

		err = writeByteToFile(filePath, body)

		if err == nil {
			data["last.update"] = time.Now().Format("2006-01-02 15:04:05")
			if v, ok := data["counter.download"].(float64); ok {
				data["counter.download"] = v + 1
			}
		}
		return
	}

	switch fileType {
	case "m3u":
		dataMap = Settings.Files.M3U
		fileExtension = ".m3u"
	case "hdhr":
		dataMap = Settings.Files.HDHR
		fileExtension = ".json"
	case "xmltv":
		dataMap = Settings.Files.XMLTV
		fileExtension = ".xml"
	}

	for dataID, d := range dataMap {
		var data, ok = d.(map[string]any)
		if !ok {
			continue
		}
		var fileSource, okSource = data["file.source"].(string)
		if !okSource {
			continue
		}
		var newProvider = false // Declare and initialize newProvider inside the loop

		if _, ok := data["new"]; ok {
			newProvider = true
			delete(data, "new")
		}

		// If an ID is available and does not match the one from the Database, the Update is skipped (goto)
		if len(fileID) > 0 && !newProvider {
			if dataID != fileID {
				goto Done
			}
		}

		switch fileType {
		case "hdhr":
			// Load from the HDHomeRun Tuner
			showInfo("Tuner:" + fileSource)
			var tunerURL = "http://" + fileSource + "/lineup.json"
			serverFileName, body, err = downloadFileFromServer(ctx, tunerURL)
		default:
			if strings.Contains(fileSource, "http://") || strings.Contains(fileSource, "https://") {
				// Load from the Remote Server
				showInfo("Download:" + redactURL(fileSource))
				serverFileName, body, err = downloadFileFromServer(ctx, fileSource)
			} else {
				// Load a local File
				showInfo("Open:" + fileSource)

				err = checkFile(fileSource)
				if err == nil {
					body, err = readByteFromFile(fileSource)
					serverFileName = filepath.Base(fileSource)
				}
			}
		}

		if err == nil {
			err = saveDateFromProvider(fileSource, serverFileName, dataID, body)
			if err == nil {
				showInfo("Save File:" + redactSource(fileSource) + " [ID: " + dataID + "]")
			}
		}

		if err != nil {
			ShowError(err, 000)
			var downloadErr = err

			if !newProvider {
				// Check whether there is an older File
				var file = System.Folder.Data + dataID + fileExtension

				err = checkFile(file)
				if err == nil {
					if len(fileID) == 0 {
						showWarning(1011)
					}
					err = downloadErr
				}

				// Increase Error Counter by 1
				if value, ok := dataMap[dataID].(map[string]any); ok {
					// Directly modify the map obtained from dataMap
					if v, ok := value["counter.error"].(float64); ok {
						value["counter.error"] = v + 1
					}
					if v, ok := value["counter.download"].(float64); ok {
						value["counter.download"] = v + 1
					}
					// No need for the separate 'data' variable here
				}
			} else {
				return downloadErr
			}
		}

		// Calculate the Margin of Error
		if !newProvider {
			if value, ok := dataMap[dataID].(map[string]any); ok {
				var counterError, okError = value["counter.error"].(float64)
				var counterDownload, okDownload = value["counter.download"].(float64)
				if okError && okDownload {
					if counterError == 0 {
						value["provider.availability"] = 100
					} else {
						value["provider.availability"] = int(counterError*100/counterDownload*-1 + 100)
					}
				}
			}
		}

		switch fileType {
		case "m3u":
			Settings.Files.M3U = dataMap
		case "hdhr":
			Settings.Files.HDHR = dataMap
		case "xmltv":
			Settings.Files.XMLTV = dataMap
			delete(Data.Cache.XMLTV, System.Folder.Data+dataID+fileExtension)
		}
		if err := saveSettings(Settings); err != nil {
			ShowError(err, 0)
		}
	Done:
	}
	return
}

// Limit the download size to 512MB to prevent DoS
var maxProviderDownloadSize int64 = 536870912

func downloadFileFromServer(ctx context.Context, providerURL string) (filename string, body []byte, err error) {
	// Provider URLs routinely carry credentials (userinfo or query tokens), and
	// callers log the returned error, so every error that can embed the URL is
	// redacted.
	_, err = url.ParseRequestURI(providerURL)
	if err != nil {
		err = redactError(err)
		return
	}

	// The provider URL (M3U, XMLTV or HDHomeRun tuner) was entered by the user,
	// so its host is exempt from Settings.BlockPrivateNetworks. Redirects to
	// other hosts are still checked.
	req, err := http.NewRequestWithContext(withTrustedURL(ctx, providerURL), "GET", providerURL, nil)
	if err != nil {
		err = redactError(err)
		return
	}

	req.Header.Set("User-Agent", Settings.UserAgent)

	client := NewHTTPClient()
	resp, err := client.Do(req)
	if err != nil {
		err = redactError(err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("%d: %s %s", resp.StatusCode, redactURL(providerURL), http.StatusText(resp.StatusCode))
		return
	}

	// Get the File Name from the Header.
	// Security: the header is controlled by an untrusted server. Parse it with
	// mime.ParseMediaType (the previous hand-rolled parser panicked on
	// "attachment; filename" with no '=') and reduce it to a base name.
	if filename = contentDispositionFilename(resp.Header.Get("Content-Disposition")); filename != "" {
		showInfo("Header filename:" + filename)
	} else {
		var cleanFilename = strings.SplitN(filepath.Base(providerURL), "?", 2)
		filename = cleanFilename[0]
	}

	// Security: Check Content-Length to avoid starting download of obviously too large files
	if resp.ContentLength > maxProviderDownloadSize {
		err = fmt.Errorf("file too large: %d bytes (max: %d)", resp.ContentLength, maxProviderDownloadSize)
		return
	}

	// Security: Use LimitReader to enforce the size limit during download
	// Read up to limit + 1 to detect truncation
	lr := io.LimitReader(resp.Body, maxProviderDownloadSize+1)
	body, err = io.ReadAll(lr)
	if err != nil {
		return
	}

	if int64(len(body)) > maxProviderDownloadSize {
		err = fmt.Errorf("file too large: exceeds %d bytes", maxProviderDownloadSize)
		// Clear body to free memory
		body = nil
		return
	}
	return
}

// redactSource prepares a provider file source for logging: URLs go through
// redactURL, local file paths are kept as they are.
func redactSource(source string) string {
	if strings.Contains(source, "://") {
		return redactURL(source)
	}
	return source
}

// contentDispositionFilename returns the sanitized filename from a
// Content-Disposition header, or "" if none can be extracted.
func contentDispositionFilename(header string) string {
	if header == "" {
		return ""
	}
	_, params, err := mime.ParseMediaType(header)
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(params["filename"])
	// Normalise both separator styles before taking the base name.
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "." || name == "/" || name == ".." {
		return ""
	}
	// Control characters (NUL, CR/LF, ...) have no place in a file name and
	// would let the server inject lines into the log, where the name is shown.
	if strings.ContainsFunc(name, unicode.IsControl) {
		return ""
	}
	return name
}
