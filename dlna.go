package main

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
)

const (
	contentDirectoryType  = "urn:schemas-upnp-org:service:ContentDirectory:1"
	connectionManagerType = "urn:schemas-upnp-org:service:ConnectionManager:1"

	// Byte-range seeking, no conversion, streaming transfer flags.
	dlnaFeatures = "DLNA.ORG_OP=01;DLNA.ORG_CI=0;DLNA.ORG_FLAGS=01700000000000000000000000000000"
)

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", localOnly(a.handleIndex))
	mux.HandleFunc("/api/status", localOnly(a.handleStatus))
	mux.HandleFunc("/api/pick", localOnly(a.handlePick))
	mux.HandleFunc("/api/folder", localOnly(a.handleSetFolder))
	mux.HandleFunc("/api/refresh", localOnly(a.handleRefresh))
	mux.HandleFunc("/api/quit", localOnly(a.handleQuit))

	mux.HandleFunc("/rootDesc.xml", a.handleDescription)
	mux.HandleFunc("/scpd/content-directory.xml", serveXML(contentDirectorySCPD))
	mux.HandleFunc("/scpd/connection-manager.xml", serveXML(connectionManagerSCPD))
	mux.HandleFunc("/ctl/content-directory", func(w http.ResponseWriter, r *http.Request) {
		a.handleSOAP(w, r, "cd")
	})
	mux.HandleFunc("/ctl/connection-manager", func(w http.ResponseWriter, r *http.Request) {
		a.handleSOAP(w, r, "cm")
	})
	mux.HandleFunc("/evt/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	mux.HandleFunc("/media/", a.handleMedia)
	return mux
}

// localOnly keeps the browsing UI and its API off the LAN.
func localOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func serveXML(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", `text/xml; charset="utf-8"`)
		w.Header().Set("Cache-Control", "max-age=1800")
		io.WriteString(w, body)
	}
}

func (a *app) handleDescription(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", `text/xml; charset="utf-8"`)
	fmt.Fprintf(w, descriptionXML, deviceType, esc(a.name), appVersion, a.udn,
		contentDirectoryType, connectionManagerType)
}

func (a *app) handleMedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/media/")
	n := a.lib.Get(id)
	if n == nil || n.IsDir {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(n.Path)
	if err != nil {
		http.Error(w, "file is no longer available", http.StatusNotFound)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	mode := "Streaming"
	if strings.HasPrefix(n.MIME, "image/") {
		mode = "Interactive"
	}
	w.Header().Set("Content-Type", n.MIME)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("transferMode.dlna.org", mode)
	w.Header().Set("contentFeatures.dlna.org", dlnaFeatures)
	if a.verbose {
		log.Printf("media %s %q range=%q", r.Method, n.Name, r.Header.Get("Range"))
	}
	// ServeContent provides range requests, HEAD, If-Range, and Last-Modified.
	http.ServeContent(w, r, n.Name, info.ModTime(), f)
}

// --- SOAP ------------------------------------------------------------------

type soapEnvelope struct {
	XMLName xml.Name
	Body    struct {
		Inner string `xml:",innerxml"`
	} `xml:"Body"`
}

func (a *app) handleSOAP(w http.ResponseWriter, r *http.Request, service string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		soapFault(w, 402, "Invalid Args")
		return
	}
	var env soapEnvelope
	if err := xml.Unmarshal(body, &env); err != nil {
		soapFault(w, 402, "Invalid Args")
		return
	}
	action, inner := actionFromInner(env.Body.Inner)
	if action == "" {
		soapFault(w, 402, "Invalid Args")
		return
	}
	if a.verbose {
		log.Printf("soap %s %s", service, action)
	}

	switch service {
	case "cd":
		switch action {
		case "Browse":
			a.soapBrowse(w, inner)
		case "Search":
			a.soapSearch(w, inner)
		case "GetSearchCapabilities":
			writeSOAP(w, contentDirectoryType, action, "<SearchCaps>dc:title</SearchCaps>")
		case "GetSortCapabilities":
			writeSOAP(w, contentDirectoryType, action, "<SortCaps>dc:title</SortCaps>")
		case "GetSystemUpdateID":
			writeSOAP(w, contentDirectoryType, action,
				fmt.Sprintf("<Id>%d</Id>", a.lib.UpdateID()))
		default:
			soapFault(w, 401, "Invalid Action")
		}
	case "cm":
		switch action {
		case "GetProtocolInfo":
			mimes := uniqueMIMEs()
			source := make([]string, 0, len(mimes))
			for _, mime := range mimes {
				source = append(source, "http-get:*:"+mime+":*")
			}
			writeSOAP(w, connectionManagerType, action,
				"<Source>"+esc(strings.Join(source, ","))+"</Source><Sink></Sink>")
		case "GetCurrentConnectionIDs":
			writeSOAP(w, connectionManagerType, action, "<ConnectionIDs>0</ConnectionIDs>")
		case "GetCurrentConnectionInfo":
			writeSOAP(w, connectionManagerType, action,
				"<RcsID>-1</RcsID><AVTransportID>-1</AVTransportID>"+
					"<ProtocolInfo></ProtocolInfo><PeerConnectionManager></PeerConnectionManager>"+
					"<PeerConnectionID>-1</PeerConnectionID><Direction>Output</Direction><Status>OK</Status>")
		default:
			soapFault(w, 401, "Invalid Action")
		}
	default:
		http.NotFound(w, r)
	}
}

func (a *app) soapBrowse(w http.ResponseWriter, inner string) {
	var req struct {
		ObjectID       string `xml:"ObjectID"`
		BrowseFlag     string `xml:"BrowseFlag"`
		StartingIndex  int    `xml:"StartingIndex"`
		RequestedCount int    `xml:"RequestedCount"`
		SortCriteria   string `xml:"SortCriteria"`
	}
	if err := xml.Unmarshal([]byte(inner), &req); err != nil {
		soapFault(w, 402, "Invalid Args")
		return
	}
	obj := a.lib.Get(req.ObjectID)
	if obj == nil {
		soapFault(w, 701, "No such object")
		return
	}

	var items []*node
	switch req.BrowseFlag {
	case "BrowseMetadata":
		items = []*node{obj}
	case "BrowseDirectChildren":
		items = a.lib.Children(obj.ID)
		sortForBrowse(items, req.SortCriteria)
	default:
		soapFault(w, 402, "Invalid Args")
		return
	}

	total := len(items)
	page := pageNodes(items, req.StartingIndex, req.RequestedCount)
	didl := buildDIDL(a.baseURL, page)
	writeSOAP(w, contentDirectoryType, "Browse", fmt.Sprintf(
		"<Result>%s</Result><NumberReturned>%d</NumberReturned>"+
			"<TotalMatches>%d</TotalMatches><UpdateID>%d</UpdateID>",
		esc(didl), len(page), total, a.lib.UpdateID()))
}

func (a *app) soapSearch(w http.ResponseWriter, inner string) {
	var req struct {
		ContainerID    string `xml:"ContainerID"`
		SearchCriteria string `xml:"SearchCriteria"`
		StartingIndex  int    `xml:"StartingIndex"`
		RequestedCount int    `xml:"RequestedCount"`
		SortCriteria   string `xml:"SortCriteria"`
	}
	if err := xml.Unmarshal([]byte(inner), &req); err != nil {
		soapFault(w, 402, "Invalid Args")
		return
	}
	if a.lib.Get(req.ContainerID) == nil {
		soapFault(w, 710, "No such container")
		return
	}
	items := a.lib.Search(req.ContainerID, req.SearchCriteria)
	sortForBrowse(items, req.SortCriteria)
	total := len(items)
	page := pageNodes(items, req.StartingIndex, req.RequestedCount)
	didl := buildDIDL(a.baseURL, page)
	writeSOAP(w, contentDirectoryType, "Search", fmt.Sprintf(
		"<Result>%s</Result><NumberReturned>%d</NumberReturned>"+
			"<TotalMatches>%d</TotalMatches><UpdateID>%d</UpdateID>",
		esc(didl), len(page), total, a.lib.UpdateID()))
}

func actionFromInner(inner string) (string, string) {
	dec := xml.NewDecoder(strings.NewReader(inner))
	for {
		token, err := dec.Token()
		if err != nil {
			return "", ""
		}
		if start, ok := token.(xml.StartElement); ok {
			return start.Name.Local, inner
		}
	}
}

func pageNodes(items []*node, start, count int) []*node {
	if start < 0 {
		start = 0
	}
	if start > len(items) {
		start = len(items)
	}
	end := len(items)
	if count > 0 && start+count < end {
		end = start + count
	}
	return items[start:end]
}

func sortForBrowse(items []*node, criteria string) {
	descending := strings.HasPrefix(strings.TrimSpace(criteria), "-")
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].IsDir != items[j].IsDir {
			return items[i].IsDir
		}
		a, b := strings.ToLower(items[i].Name), strings.ToLower(items[j].Name)
		if a == b {
			return items[i].Name < items[j].Name
		}
		if descending {
			return a > b
		}
		return a < b
	})
}

func buildDIDL(baseURL string, items []*node) string {
	var b strings.Builder
	b.WriteString(`<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" ` +
		`xmlns:dc="http://purl.org/dc/elements/1.1/" ` +
		`xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" ` +
		`xmlns:dlna="urn:schemas-dlna-org:metadata-1-0/">`)
	for _, n := range items {
		if n.IsDir {
			fmt.Fprintf(&b, `<container id="%s" parentID="%s" restricted="1" searchable="0" childCount="%d">`,
				esc(n.ID), esc(n.ParentID), len(n.Children))
			fmt.Fprintf(&b, `<dc:title>%s</dc:title><upnp:class>%s</upnp:class></container>`,
				esc(n.Name), esc(n.Class))
			continue
		}
		fmt.Fprintf(&b, `<item id="%s" parentID="%s" restricted="1">`, esc(n.ID), esc(n.ParentID))
		fmt.Fprintf(&b, `<dc:title>%s</dc:title><upnp:class>%s</upnp:class>`,
			esc(n.Name), esc(n.Class))
		fmt.Fprintf(&b, `<res protocolInfo="http-get:*:%s:%s" size="%d">%s/media/%s</res>`,
			esc(n.MIME), dlnaFeatures, n.Size, esc(baseURL), esc(n.ID))
		b.WriteString(`</item>`)
	}
	b.WriteString(`</DIDL-Lite>`)
	return b.String()
}

func writeSOAP(w http.ResponseWriter, service, action, inner string) {
	w.Header().Set("Content-Type", `text/xml; charset="utf-8"`)
	io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?>`+
		`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" `+
		`s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body>`+
		`<u:`+action+`Response xmlns:u="`+service+`">`+inner+
		`</u:`+action+`Response></s:Body></s:Envelope>`)
}

func soapFault(w http.ResponseWriter, code int, description string) {
	w.Header().Set("Content-Type", `text/xml; charset="utf-8"`)
	w.WriteHeader(http.StatusInternalServerError)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>`+
		`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" `+
		`s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><s:Fault>`+
		`<faultcode>s:Client</faultcode><faultstring>UPnPError</faultstring><detail>`+
		`<UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>%d</errorCode>`+
		`<errorDescription>%s</errorDescription></UPnPError></detail></s:Fault>`+
		`</s:Body></s:Envelope>`, code, esc(description))
}

// esc escapes text for XML element content and attributes.
func esc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// --- XML documents ---------------------------------------------------------

const descriptionXML = `<?xml version="1.0" encoding="utf-8"?>
<root xmlns="urn:schemas-upnp-org:device-1-0" xmlns:dlna="urn:schemas-dlna-org:device-1-0">
<specVersion><major>1</major><minor>0</minor></specVersion>
<device>
<deviceType>%s</deviceType>
<friendlyName>%s</friendlyName>
<manufacturer>MacDLNA</manufacturer>
<modelName>MacDLNA</modelName>
<modelDescription>Tiny DLNA media server for macOS</modelDescription>
<modelNumber>%s</modelNumber>
<UDN>%s</UDN>
<dlna:X_DLNADOC>DMS-1.50</dlna:X_DLNADOC>
<serviceList>
<service>
<serviceType>%s</serviceType>
<serviceId>urn:upnp-org:serviceId:ContentDirectory</serviceId>
<SCPDURL>/scpd/content-directory.xml</SCPDURL>
<controlURL>/ctl/content-directory</controlURL>
<eventSubURL>/evt/content-directory</eventSubURL>
</service>
<service>
<serviceType>%s</serviceType>
<serviceId>urn:upnp-org:serviceId:ConnectionManager</serviceId>
<SCPDURL>/scpd/connection-manager.xml</SCPDURL>
<controlURL>/ctl/connection-manager</controlURL>
<eventSubURL>/evt/connection-manager</eventSubURL>
</service>
</serviceList>
</device>
</root>
`

const contentDirectorySCPD = `<?xml version="1.0" encoding="utf-8"?>
<scpd xmlns="urn:schemas-upnp-org:service-1-0">
<specVersion><major>1</major><minor>0</minor></specVersion>
<actionList>
<action><name>GetSearchCapabilities</name><argumentList>
<argument><name>SearchCaps</name><direction>out</direction><relatedStateVariable>SearchCapabilities</relatedStateVariable></argument>
</argumentList></action>
<action><name>GetSortCapabilities</name><argumentList>
<argument><name>SortCaps</name><direction>out</direction><relatedStateVariable>SortCapabilities</relatedStateVariable></argument>
</argumentList></action>
<action><name>GetSystemUpdateID</name><argumentList>
<argument><name>Id</name><direction>out</direction><relatedStateVariable>SystemUpdateID</relatedStateVariable></argument>
</argumentList></action>
<action><name>Browse</name><argumentList>
<argument><name>ObjectID</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_ObjectID</relatedStateVariable></argument>
<argument><name>BrowseFlag</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_BrowseFlag</relatedStateVariable></argument>
<argument><name>Filter</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_Filter</relatedStateVariable></argument>
<argument><name>StartingIndex</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_Index</relatedStateVariable></argument>
<argument><name>RequestedCount</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_Count</relatedStateVariable></argument>
<argument><name>SortCriteria</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_SortCriteria</relatedStateVariable></argument>
<argument><name>Result</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_Result</relatedStateVariable></argument>
<argument><name>NumberReturned</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_Count</relatedStateVariable></argument>
<argument><name>TotalMatches</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_Count</relatedStateVariable></argument>
<argument><name>UpdateID</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_UpdateID</relatedStateVariable></argument>
</argumentList></action>
<action><name>Search</name><argumentList>
<argument><name>ContainerID</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_ObjectID</relatedStateVariable></argument>
<argument><name>SearchCriteria</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_SearchCriteria</relatedStateVariable></argument>
<argument><name>Filter</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_Filter</relatedStateVariable></argument>
<argument><name>StartingIndex</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_Index</relatedStateVariable></argument>
<argument><name>RequestedCount</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_Count</relatedStateVariable></argument>
<argument><name>SortCriteria</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_SortCriteria</relatedStateVariable></argument>
<argument><name>Result</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_Result</relatedStateVariable></argument>
<argument><name>NumberReturned</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_Count</relatedStateVariable></argument>
<argument><name>TotalMatches</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_Count</relatedStateVariable></argument>
<argument><name>UpdateID</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_UpdateID</relatedStateVariable></argument>
</argumentList></action>
</actionList>
<serviceStateTable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_ObjectID</name><dataType>string</dataType></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_Result</name><dataType>string</dataType></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_SearchCriteria</name><dataType>string</dataType></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_BrowseFlag</name><dataType>string</dataType><allowedValueList>
<allowedValue>BrowseMetadata</allowedValue><allowedValue>BrowseDirectChildren</allowedValue>
</allowedValueList></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_Filter</name><dataType>string</dataType></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_SortCriteria</name><dataType>string</dataType></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_Index</name><dataType>ui4</dataType></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_Count</name><dataType>ui4</dataType></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_UpdateID</name><dataType>ui4</dataType></stateVariable>
<stateVariable sendEvents="no"><name>SearchCapabilities</name><dataType>string</dataType></stateVariable>
<stateVariable sendEvents="no"><name>SortCapabilities</name><dataType>string</dataType></stateVariable>
<stateVariable sendEvents="yes"><name>SystemUpdateID</name><dataType>ui4</dataType></stateVariable>
<stateVariable sendEvents="yes"><name>ContainerUpdateIDs</name><dataType>string</dataType></stateVariable>
</serviceStateTable>
</scpd>
`

const connectionManagerSCPD = `<?xml version="1.0" encoding="utf-8"?>
<scpd xmlns="urn:schemas-upnp-org:service-1-0">
<specVersion><major>1</major><minor>0</minor></specVersion>
<actionList>
<action><name>GetProtocolInfo</name><argumentList>
<argument><name>Source</name><direction>out</direction><relatedStateVariable>SourceProtocolInfo</relatedStateVariable></argument>
<argument><name>Sink</name><direction>out</direction><relatedStateVariable>SinkProtocolInfo</relatedStateVariable></argument>
</argumentList></action>
<action><name>GetCurrentConnectionIDs</name><argumentList>
<argument><name>ConnectionIDs</name><direction>out</direction><relatedStateVariable>CurrentConnectionIDs</relatedStateVariable></argument>
</argumentList></action>
<action><name>GetCurrentConnectionInfo</name><argumentList>
<argument><name>ConnectionID</name><direction>in</direction><relatedStateVariable>A_ARG_TYPE_ConnectionID</relatedStateVariable></argument>
<argument><name>RcsID</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_RcsID</relatedStateVariable></argument>
<argument><name>AVTransportID</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_AVTransportID</relatedStateVariable></argument>
<argument><name>ProtocolInfo</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_ProtocolInfo</relatedStateVariable></argument>
<argument><name>PeerConnectionManager</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_ConnectionManager</relatedStateVariable></argument>
<argument><name>PeerConnectionID</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_ConnectionID</relatedStateVariable></argument>
<argument><name>Direction</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_Direction</relatedStateVariable></argument>
<argument><name>Status</name><direction>out</direction><relatedStateVariable>A_ARG_TYPE_ConnectionStatus</relatedStateVariable></argument>
</argumentList></action>
</actionList>
<serviceStateTable>
<stateVariable sendEvents="yes"><name>SourceProtocolInfo</name><dataType>string</dataType></stateVariable>
<stateVariable sendEvents="yes"><name>SinkProtocolInfo</name><dataType>string</dataType></stateVariable>
<stateVariable sendEvents="yes"><name>CurrentConnectionIDs</name><dataType>string</dataType></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_ConnectionStatus</name><dataType>string</dataType><allowedValueList>
<allowedValue>OK</allowedValue><allowedValue>ContentFormatMismatch</allowedValue>
<allowedValue>InsufficientBandwidth</allowedValue><allowedValue>UnreliableChannel</allowedValue>
<allowedValue>Unknown</allowedValue>
</allowedValueList></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_ConnectionManager</name><dataType>string</dataType></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_Direction</name><dataType>string</dataType><allowedValueList>
<allowedValue>Input</allowedValue><allowedValue>Output</allowedValue>
</allowedValueList></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_ProtocolInfo</name><dataType>string</dataType></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_ConnectionID</name><dataType>i4</dataType></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_AVTransportID</name><dataType>i4</dataType></stateVariable>
<stateVariable sendEvents="no"><name>A_ARG_TYPE_RcsID</name><dataType>i4</dataType></stateVariable>
</serviceStateTable>
</scpd>
`
