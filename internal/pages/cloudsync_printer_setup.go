package pages

import (
	"context"
	"errors"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/lanip"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Printer set-up from my. (ut-docs#8963): this till's receipt printer, its
// default kitchen printer and the printer of each kitchen station.
//
// The till writes bytes to whatever these settings name, so what the cloud
// may set is narrower than what a manager may type at the till: a private
// IPv4 address that is not this till's own (no host name, which could later
// point elsewhere), without a port, on a raw printing port or found by this
// till's own last search, or a known printer device path, never any file. A sent address is checked in every
// mode: the till's own form shows it, also while the mode does not use it.

var (
	errPrinterAddress = printerRefusal("address", "The printer address must be another device in the shop's own network, with no port, a port from 9100 to 9109, or one this till found in its last search.")
	errPrinterDevice  = printerRefusal("device", "The printer connection must be a printer port of this till.")
	errPrinterQueue   = printerRefusal("queue", "The printer name contains characters that cannot be used.")
)

// printerRefusal carries a key next to the English sentence, so my. can say it
// in the owner's language (cloudsync.ReasonError).
func printerRefusal(key, msg string) error {
	return &cloudsync.ReasonError{Key: "printersetup.error." + key, Message: msg}
}

var (
	printerDevicePath = regexp.MustCompile(`^/dev/(usb/lp|lp|ttyUSB|ttyACM|rfcomm)[0-9]{1,3}$`)
	// No dot: an address or a host name is never stored as a printer's name.
	printerQueueName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,126}$`)
)

// lanPrinterAddress reports whether addr is another device's private IPv4
// address, without a port or on a raw printing port.
func lanPrinterAddress(addr string) bool {
	return otherDeviceAddress(addr, 9100, 9109)
}

// foundPrinterAddress is what a search may answer: a printer that announces
// itself may listen on another port, never on a system one.
func foundPrinterAddress(addr string) bool {
	return otherDeviceAddress(addr, 1024, 65535)
}

// settablePrinterAddress is a network printer my. may set: one with the usual
// port, or one that this till's own last search found.
func settablePrinterAddress(addr string) bool {
	if lanPrinterAddress(addr) {
		return true
	}
	printerSearch.Lock()
	defer printerSearch.Unlock()
	return printerSearch.last != nil && foundPrinterAddress(addr) &&
		slices.ContainsFunc(printerSearch.last.Found, func(f foundPrinter) bool { return f.Address == addr })
}

func otherDeviceAddress(addr string, minPort, maxPort int) bool {
	host := addr
	if h, p, err := net.SplitHostPort(addr); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || n < minPort || n > maxPort {
			return false
		}
		host = h
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.To4() != nil && ip.IsPrivate() && !slices.ContainsFunc(ownLANAddresses(), ip.Equal)
}

// ownLANAddresses are this till's own addresses; a var only as a test seam.
var ownLANAddresses = lanip.IPv4s

// kitchenPrinterAddress is a station's or the kitchen's printer: a network
// address or a printer port of this till (print.TransportForAddress).
func kitchenPrinterAddress(addr string) bool {
	return settablePrinterAddress(addr) || printerDevicePath.MatchString(addr)
}

func cloudSetPrinter(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	fields := []struct{ name, key string }{
		{"mode", keyPrinterMode}, {"address", keyPrinterAddress}, {"device", keyPrinterDevice},
		{"charset", keyPrinterCharset}, {"drawer_pin", keyPrinterDrawerPin}, {"kitchen_address", keyPrinterKitchen},
	}
	now, sent := map[string]string{}, map[string]bool{}
	writes := map[string]string{}
	for _, f := range fields {
		stored, _, err := d.Settings.Get(ctx, f.key)
		if err != nil {
			return "", err
		}
		now[f.name] = strings.TrimSpace(stored)
		v, ok := p.Str(f.name)
		if !ok {
			return "", errors.New("bad " + f.name)
		}
		if v == nil {
			continue
		}
		sent[f.name] = true
		if *v != now[f.name] {
			now[f.name] = *v
			writes[f.key] = *v
		}
	}
	if len(sent) == 0 {
		return "", errors.New("nothing to change")
	}
	if err := checkPrinterSetup(now, sent); err != nil {
		return "", err
	}
	if len(writes) == 0 {
		return "printer unchanged", nil
	}
	cc := data.ChangeContext{Source: data.ChangeSourceUser, Origin: data.OriginCloud}
	// settings-write:allow a cloud set_printer directive: printer.* is per till and the directive names this one
	if err := d.Settings.SetMany(data.WithChange(ctx, cc), writes); err != nil {
		return "", err
	}
	// No address in the audit, as POST /api/settings/printer (ut-docs#866).
	auditCloudDirective(ctx, d, "settings", "printer", "printer_settings_changed", map[string]any{
		"mode": now["mode"], "charset": now["charset"], "drawer_pin": now["drawer_pin"],
		"address_changed": sent["address"] || sent["device"], "kitchen_changed": sent["kitchen_address"],
	})
	return "printer saved", nil
}

// checkPrinterSetup checks the set-up as it would be after the change. What
// a manager typed at the till is not judged unless this change touches it.
func checkPrinterSetup(now map[string]string, sent map[string]bool) error {
	addr := now["address"]
	switch now["mode"] {
	case "network":
		if (sent["mode"] || sent["address"]) && !settablePrinterAddress(addr) {
			return errPrinterAddress
		}
	case "device":
		if (sent["mode"] || sent["device"]) && !printerDevicePath.MatchString(now["device"]) {
			return errPrinterDevice
		}
	case "system":
		if (sent["mode"] || sent["address"]) && addr != "" && !printerQueueName.MatchString(addr) {
			return errPrinterQueue
		}
	case "off":
	case "":
		if sent["mode"] {
			return errors.New("bad mode")
		}
	default:
		return errors.New("bad mode")
	}
	if sent["address"] && addr != "" && now["mode"] != "system" && !settablePrinterAddress(addr) {
		return errPrinterAddress
	}
	if sent["device"] && now["device"] != "" && !printerDevicePath.MatchString(now["device"]) {
		return errPrinterDevice
	}
	if sent["charset"] {
		switch now["charset"] {
		case "utf8", "ascii", "cp858", "win1250", "win1257", "win1253", "win1254":
		default:
			return errors.New("bad charset")
		}
	}
	if sent["drawer_pin"] && now["drawer_pin"] != "2" && now["drawer_pin"] != "5" {
		return errors.New("bad drawer_pin")
	}
	if a := now["kitchen_address"]; sent["kitchen_address"] && a != "" && !kitchenPrinterAddress(a) {
		return errPrinterAddress
	}
	return nil
}

func cloudSetStationPrinter(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	addr, ok := p.Str("address")
	if !ok || addr == nil {
		return "", errors.New("bad address")
	}
	repo := data.NewPOSRepo(d.Db)
	id := p.ID("station_id")
	st, found, err := repo.GetKitchenStation(ctx, id)
	if err != nil {
		return "", err
	}
	if !found {
		return "", kitchenStationNotFound(id)
	}
	if *addr != "" && !kitchenPrinterAddress(*addr) {
		return "", errPrinterAddress
	}
	msg := "printer of kitchen station " + st.Name + " saved"
	if strings.TrimSpace(st.PrinterAddress) == *addr {
		return msg, nil
	}
	if *addr == "" && st.Enabled && st.PrintsTickets() {
		return "", kitchenStationRefusal("kitchenstations.error.printer_first")
	}
	if err := repo.SetKitchenStationPrinterAddress(ctx, id, *addr); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "kitchen_station", id, "kitchen_station_printer", map[string]any{"has_printer": *addr != ""})
	return msg, nil
}

// maxFoundPrinters bounds the reported search result.
const maxFoundPrinters = 32

type foundPrinter struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

// printerSearchReport is the last search my. asked for: searching, done or
// failed. Found is null unless done, so a failure never reads as "none".
type printerSearchReport struct {
	State string         `json:"state"`
	At    string         `json:"at"`
	Found []foundPrinter `json:"found"`
}

// printerSearch is the one search of this process; a restart forgets it.
var printerSearch struct {
	sync.Mutex
	last *printerSearchReport
}

// cloudFindPrinters starts the search and answers at once: it takes up to
// discoverPrintersTimeout, and the check-in must not wait for it.
func cloudFindPrinters(ctx context.Context, d *common.Deps, _ cloudsync.ShopSetupPayload) (string, error) {
	printerSearch.Lock()
	defer printerSearch.Unlock()
	if printerSearch.last != nil && printerSearch.last.State == "searching" {
		return "search already running", nil
	}
	printerSearch.last = &printerSearchReport{State: "searching", At: time.Now().UTC().Format(time.RFC3339)}
	bg := context.WithoutCancel(ctx)
	d.AsyncWork.Add(1)
	go func() {
		defer logging.RecoverAndLog("cloudsync.findPrinters")
		defer d.AsyncWork.Done()
		res := &printerSearchReport{State: "failed"}
		// Deferred so a panic in the search still ends it.
		defer func() {
			res.At = time.Now().UTC().Format(time.RFC3339)
			printerSearch.Lock()
			printerSearch.last = res
			printerSearch.Unlock()
			select { // my. shows the list now, not at the next tick
			case d.CloudSyncNow <- struct{}{}:
			default:
			}
		}()
		if discovery.LANDisabled() {
			return // no search ran: "failed", never "none found"
		}
		found, err := discoveryBrowsePrinters(bg, discoverPrintersTimeout)
		if err != nil {
			logging.L().Warnf("cloudsync: printer search: %v", err)
			return
		}
		list := []foundPrinter{}
		for _, c := range found {
			if len(list) < maxFoundPrinters && foundPrinterAddress(c.Address) {
				list = append(list, foundPrinter{Name: peripheralName(c.Name), Address: c.Address})
			}
		}
		res.State, res.Found = "done", list
	}()
	return "search started", nil
}

type stationPrinter struct {
	ID      string `json:"id"`
	Address string `json:"address"`
}

type printerSetupReport struct {
	Mode           string `json:"mode"`
	Address        string `json:"address"`
	Device         string `json:"device"`
	Charset        string `json:"charset"`
	DrawerPin      string `json:"drawer_pin"`
	KitchenAddress string `json:"kitchen_address"`
	// PaperMM is fixed: the layouts are made for 80 mm paper (print.Width).
	PaperMM  int                  `json:"paper_mm"`
	Stations []stationPrinter     `json:"stations"`
	Search   *printerSearchReport `json:"search"`
}

// remotePrinterSetupReport is this till's `printer_setup`. Unlike the
// peripherals report it carries the shop's private printer addresses: my.
// sets them, so it must show them.
func remotePrinterSetupReport(ctx context.Context, d *common.Deps) any {
	cfg, err := resolvePrinterConfig(ctx, d, false)
	if err != nil {
		logging.L().Warnf("cloudsync: printer setup report: %v", err)
		return nil
	}
	stations, err := data.NewPOSRepo(d.Db).ListKitchenStations(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: printer setup report: stations: %v", err)
		return nil
	}
	rep := printerSetupReport{
		Mode: cfg.Mode, Address: cfg.Address, Device: cfg.Device, Charset: cfg.Charset,
		DrawerPin: strconv.Itoa(cfg.DrawerPin), KitchenAddress: cfg.KitchenAddress, PaperMM: 80,
		Stations: []stationPrinter{},
	}
	for _, s := range stations {
		if len(rep.Stations) == remoteReportMaxStations {
			break
		}
		rep.Stations = append(rep.Stations, stationPrinter{ID: s.ID, Address: strings.TrimSpace(s.PrinterAddress)})
	}
	// The report is compared by its content: a stable order.
	slices.SortFunc(rep.Stations, func(a, b stationPrinter) int { return strings.Compare(a.ID, b.ID) })
	printerSearch.Lock()
	defer printerSearch.Unlock()
	rep.Search = printerSearch.last
	return rep
}
