package pages

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
)

// exportFileName is the only shape of file the download serves: what Export
// writes (timestamp_from-to.tar, its .sha256, the two certificate files).
var exportFileName = regexp.MustCompile(`^(\d{8}T\d{6}Z_\d+-\d+\.tar(\.sha256)?|certificates\.bin|serials\.bin|index\.json)$`)

func sdExportDir(serial string) string {
	if serial == "" {
		serial = "unknown"
	}
	return paths.Data("fiscal", "exports", filepath.Base(serial))
}

func registerFiscalDeviceExport(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /ui/fiscal/device/export", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := sdGate(d, w, r, false); !ok {
			return
		}
		st := signingdevice.Default().Status()
		hist, _ := signingdevice.ListExports(sdExportDir(st.Serial))
		httpx.Render("ui/pages/fiscal_hw_export.html", sdPage(d, r, "fiscal.device.export.title", map[string]any{
			"history": reverseExports(hist), "needPIN": r.URL.Query().Get("pin") == "1",
		}))(w, r)
	})

	mux.HandleFunc("POST /api/fiscal/device/export", func(w http.ResponseWriter, r *http.Request) {
		// The Admin PIN may be needed: loopback only, like every secret route.
		pin := readSecret(r, "admin_pin")
		defer pin.Zero()
		actor, ok := sdGate(d, w, r, true)
		if !ok {
			return
		}
		_, guard := sdWizardNow()
		st := signingdevice.Default().Status()
		res, err := signingdevice.Default().Export(r.Context(), signingdevice.ExportOptions{
			Dir: sdExportDir(st.Serial), AdminPIN: pin, Sure: r.FormValue("sure") == "1",
		}, guard)
		if err != nil {
			extra := map[string]any{"needPIN": errors.Is(err, signingdevice.ErrNeedAdminPIN), "needsSure": errors.Is(err, signingdevice.ErrNeedsSure)}
			key := "fiscal.device.export.error.generic"
			var ee *signingdevice.ExportError
			switch {
			case extra["needPIN"].(bool):
				key = "fiscal.device.export.need_admin_pin"
			case extra["needsSure"].(bool):
				key = "fiscal.device.setup.error.third_try_warning"
			case errors.As(err, &ee):
				key = "fiscal.device.export.error." + ee.Reason
			}
			if tse.KindOf(err) == tse.KindNotAuthenticated {
				key = "fiscal.device.setup.error.pin_wrong"
			}
			extra["errorKey"] = key
			sdAudit(r.Context(), d, actor, "till", "fiscal_device_export_failed", map[string]any{"reason": key})
			w.WriteHeader(http.StatusUnprocessableEntity)
			hist, _ := signingdevice.ListExports(sdExportDir(st.Serial))
			extra["history"] = reverseExports(hist)
			httpx.Render("ui/pages/fiscal_hw_export.html", sdPage(d, r, "fiscal.device.export.title", extra))(w, r)
			return
		}
		_ = sdSet(r.Context(), d, map[string]string{
			keySDLastExportAt:  res.At.Format(time.RFC3339),
			keySDLastExportCtr: uitoa(res.ToCounter),
			keySDLastExportSum: res.SHA256,
		})
		sdAudit(r.Context(), d, actor, "till", "fiscal_device_export_completed", map[string]any{
			"file": res.File, "sha256": res.SHA256, "from_counter": res.FromCounter, "to_counter": res.ToCounter,
		})
		hist, _ := signingdevice.ListExports(sdExportDir(st.Serial))
		httpx.Render("ui/pages/fiscal_hw_export.html", sdPage(d, r, "fiscal.device.export.title", map[string]any{
			"done": true, "file": res.File, "history": reverseExports(hist),
		}))(w, r)
	})

	// Owner-only download of an export file (the second-medium copy). Loopback
	// or TLS: never plain HTTP across a LAN.
	mux.HandleFunc("GET /api/fiscal/device/export/{name}", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := sdGate(d, w, r, false); !ok {
			return
		}
		if !isLoopbackAddr(r.RemoteAddr) && r.TLS == nil {
			httpx.RenderError(w, r, http.StatusForbidden, "fiscaldevice.error.owner_required", nil)
			return
		}
		name := r.PathValue("name")
		if !exportFileName.MatchString(name) || strings.ContainsAny(name, `/\`) {
			httpx.RenderError(w, r, http.StatusNotFound, "fiscaldevice.error.not_found", nil)
			return
		}
		// Only a regular file Export wrote: a symlink planted in the export
		// directory is never followed out of it.
		full := filepath.Join(sdExportDir(signingdevice.Default().Status().Serial), name)
		if li, lerr := os.Lstat(full); lerr != nil || !li.Mode().IsRegular() {
			httpx.RenderError(w, r, http.StatusNotFound, "fiscaldevice.error.not_found", nil)
			return
		}
		f, err := os.Open(full)
		if err != nil {
			httpx.RenderError(w, r, http.StatusNotFound, "fiscaldevice.error.not_found", nil)
			return
		}
		defer f.Close()
		fi, _ := f.Stat()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, name, fi.ModTime(), f)
	})
}

func reverseExports(in []signingdevice.ExportIndexEntry) []signingdevice.ExportIndexEntry {
	out := make([]signingdevice.ExportIndexEntry, 0, len(in))
	for i := len(in) - 1; i >= 0; i-- {
		out = append(out, in[i])
	}
	return out
}
