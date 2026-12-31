package node

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// UPnP Internet Gateway Device: SSDP discovery, then SOAP AddPortMapping /
// GetExternalIPAddress / DeletePortMapping. Stdlib only.

const (
	upnpLease     = 3600
	ssdpAddr      = "239.255.255.250:1900"
	upnpWANIP     = "urn:schemas-upnp-org:service:WANIPConnection:1"
	upnpWANPPP    = "urn:schemas-upnp-org:service:WANPPPConnection:1"
	upnpIGDSearch = "urn:schemas-upnp-org:device:InternetGatewayDevice:1"
)

type upnpClient struct {
	controlURL string
	service    string
	http       *http.Client
}

type upnpMapping struct {
	client       *upnpClient
	externalIP   string
	externalPort string
	internalPort string
}

func upnpDiscover(timeout time.Duration) (*upnpClient, error) {
	locations, err := ssdpSearch(timeout)
	if err != nil {
		return nil, err
	}
	var last error
	for _, loc := range locations {
		c, err := upnpFromLocation(loc, timeout)
		if err != nil {
			last = err
			continue
		}
		return c, nil
	}
	if last != nil {
		return nil, last
	}
	return nil, fmt.Errorf("UPnP: no Internet Gateway Device answered")
}

func ssdpSearch(timeout time.Duration) ([]string, error) {
	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	msg := "M-SEARCH * HTTP/1.1\r\n" +
		"HOST: " + ssdpAddr + "\r\n" +
		"MAN: \"ssdp:discover\"\r\n" +
		"MX: 2\r\n" +
		"ST: " + upnpIGDSearch + "\r\n" +
		"\r\n"
	dst, err := net.ResolveUDPAddr("udp4", ssdpAddr)
	if err != nil {
		return nil, err
	}
	if _, err := conn.WriteTo([]byte(msg), dst); err != nil {
		return nil, err
	}

	seen := map[string]bool{}
	var locs []string
	buf := make([]byte, 2048)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			break
		}
		loc := ssdpLocation(string(buf[:n]))
		if loc == "" || seen[loc] {
			continue
		}
		seen[loc] = true
		locs = append(locs, loc)
	}
	if len(locs) == 0 {
		return nil, fmt.Errorf("UPnP: SSDP search found no gateway")
	}
	return locs, nil
}

func ssdpLocation(resp string) string {
	for _, line := range strings.Split(resp, "\n") {
		line = strings.TrimSpace(line)
		if len(line) >= 9 && strings.EqualFold(line[:9], "location:") {
			return strings.TrimSpace(line[9:])
		}
	}
	return ""
}

type upnpRoot struct {
	Device upnpDevice `xml:"device"`
}
type upnpDevice struct {
	DeviceType string       `xml:"deviceType"`
	Devices    []upnpDevice `xml:"deviceList>device"`
	Services   []upnpSvc    `xml:"serviceList>service"`
}
type upnpSvc struct {
	ServiceType string `xml:"serviceType"`
	ControlURL  string `xml:"controlURL"`
}

func upnpFromLocation(location string, timeout time.Duration) (*upnpClient, error) {
	base, err := url.Parse(location)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(location)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var root upnpRoot
	if err := xml.Unmarshal(body, &root); err != nil {
		return nil, err
	}
	svc, control := findWANService(root.Device)
	if control == "" {
		return nil, fmt.Errorf("UPnP: %s has no WANIPConnection/WANPPPConnection", location)
	}
	cu, err := base.Parse(control)
	if err != nil {
		return nil, err
	}
	return &upnpClient{controlURL: cu.String(), service: svc, http: client}, nil
}

func findWANService(d upnpDevice) (service, control string) {
	for _, s := range d.Services {
		if s.ServiceType == upnpWANIP || s.ServiceType == upnpWANPPP {
			return s.ServiceType, s.ControlURL
		}
	}
	for _, child := range d.Devices {
		if svc, ctl := findWANService(child); ctl != "" {
			return svc, ctl
		}
	}
	return "", ""
}

func (c *upnpClient) soap(action, body string) ([]byte, error) {
	env := `<?xml version="1.0"?>` +
		`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">` +
		`<s:Body>` + body + `</s:Body></s:Envelope>`
	req, err := http.NewRequest(http.MethodPost, c.controlURL, strings.NewReader(env))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header.Set("SOAPAction", `"`+c.service+`#`+action+`"`)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("UPnP %s: HTTP %d", action, resp.StatusCode)
	}
	if bytes.Contains(out, []byte("Fault")) {
		return nil, fmt.Errorf("UPnP %s: SOAP fault", action)
	}
	return out, nil
}

func (c *upnpClient) externalIP() (string, error) {
	body := `<u:GetExternalIPAddress xmlns:u="` + c.service + `"></u:GetExternalIPAddress>`
	out, err := c.soap("GetExternalIPAddress", body)
	if err != nil {
		return "", err
	}
	ip := xmlTag(string(out), "NewExternalIPAddress")
	if net.ParseIP(ip) == nil {
		return "", fmt.Errorf("UPnP: gateway reported no external IP")
	}
	return ip, nil
}

func (c *upnpClient) addMapping(internalIP, internalPort, externalPort string) error {
	body := fmt.Sprintf(`<u:AddPortMapping xmlns:u="%s">`+
		`<NewRemoteHost></NewRemoteHost>`+
		`<NewExternalPort>%s</NewExternalPort>`+
		`<NewProtocol>TCP</NewProtocol>`+
		`<NewInternalPort>%s</NewInternalPort>`+
		`<NewInternalClient>%s</NewInternalClient>`+
		`<NewEnabled>1</NewEnabled>`+
		`<NewPortMappingDescription>DNAS</NewPortMappingDescription>`+
		`<NewLeaseDuration>%d</NewLeaseDuration>`+
		`</u:AddPortMapping>`, c.service, externalPort, internalPort, internalIP, upnpLease)
	_, err := c.soap("AddPortMapping", body)
	return err
}

func (c *upnpClient) deleteMapping(externalPort string) error {
	body := fmt.Sprintf(`<u:DeletePortMapping xmlns:u="%s">`+
		`<NewRemoteHost></NewRemoteHost>`+
		`<NewExternalPort>%s</NewExternalPort>`+
		`<NewProtocol>TCP</NewProtocol>`+
		`</u:DeletePortMapping>`, c.service, externalPort)
	_, err := c.soap("DeletePortMapping", body)
	return err
}

func xmlTag(s, tag string) string {
	open, close := "<"+tag+">", "</"+tag+">"
	i := strings.Index(s, open)
	if i < 0 {
		return ""
	}
	s = s[i+len(open):]
	j := strings.Index(s, close)
	if j < 0 {
		return ""
	}
	return strings.TrimSpace(s[:j])
}

func localIPv4() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if v4 := ip.To4(); v4 != nil && !v4.IsLoopback() {
				return v4.String()
			}
		}
	}
	return ""
}

func upnpMap(internalPort string, timeout time.Duration) (*upnpMapping, error) {
	c, err := upnpDiscover(timeout)
	if err != nil {
		return nil, err
	}
	lan := localIPv4()
	if lan == "" {
		return nil, fmt.Errorf("UPnP: no LAN IPv4 address to map")
	}
	if err := c.addMapping(lan, internalPort, internalPort); err != nil {
		return nil, err
	}
	ext, err := c.externalIP()
	if err != nil {
		_ = c.deleteMapping(internalPort)
		return nil, err
	}
	return &upnpMapping{client: c, externalIP: ext, externalPort: internalPort, internalPort: internalPort}, nil
}
