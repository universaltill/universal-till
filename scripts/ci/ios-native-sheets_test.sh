#!/usr/bin/env bash
#
# Wiring guard for the iOS share-sheet and print-sheet bridges (ut-docs#7446,
# #7453). The Swift compiles only on ios-ci's macOS runner and the sheets
# need a simulator, so this pins the properties that make them safe:
#   - the handlers are registered only through NativeSheets (built only when
#     the UT_NATIVE_SHEETS switch is on), in the PAGE content world, under the
#     names the web side calls;
#   - both bridges answer only the till origin's main frame, and print also
#     asks PrintRule (no print on self-order pages);
#   - the download policy touches only the main frame's till-origin
#     attachment responses;
#   - web/public/inline-actions.js calls both handler names.
# Self-tested against broken fixtures so each check can actually fail.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"

check() {
  local web="$1" sheets="$2" share="$3" prnt="$4" js="$5" dl="$6" bad=0
  code() { grep -v '^ *//' "$1"; }
  # TillWebView: only through makeIfEnabled; never registers the bridges itself.
  grep -q 'NativeSheets.makeIfEnabled()' "$web" || { echo "TillWebView does not build NativeSheets through makeIfEnabled"; bad=1; }
  grep -q 'sheets?.install(on:' "$web" || { echo "TillWebView does not install the bridges through NativeSheets"; bad=1; }
  web_code="$(code "$web")"
  if grep -q 'ShareBridge\|PrintBridge' <<<"$web_code"; then echo "TillWebView registers a bridge directly, bypassing the switch"; bad=1; fi
  grep -q 'sheets?.policy(for: action)' "$web" || { echo "navigation action policy is not routed through NativeSheets"; bad=1; }
  grep -q 'sheets?.policy(for: navigationResponse) == .download' "$web" || { echo "response policy is not routed through NativeSheets"; bad=1; }
  grep -qF 'decisionHandler(navigationResponse.canShowMIMEType ? .allow : .cancel)' "$web" || { echo "response policy does not fall back to WebKit's own default (canShowMIMEType ? allow : ignore)"; bad=1; }
  grep -q 'webView.startDownload(using: action.request)' "$web" || { echo "link download is not started natively (WebKit never creates it for .download)"; bad=1; }
  grep -q 'startDownload(using: URLRequest(url: url))' "$web" || { echo "attachment response download is not started natively"; bad=1; }
  grep -q 'self?.sheets?.adopt(download)' "$web" || { echo "started downloads are not adopted by NativeSheets"; bad=1; }
  grep -q 'sheets?.attach(webView)' "$web" || { echo "bridges never given the web view"; bad=1; }
  # NativeSheets
  grep -q 'contentWorld: *\.page, name: ShareBridge.name' "$sheets" || { echo "utShare not registered in the page world"; bad=1; }
  grep -q 'contentWorld: *\.page, name: PrintBridge.name' "$sheets" || { echo "utPrint not registered in the page world"; bad=1; }
  grep -q 'NativeSheetsFeature.isEnabled(info: info) ? NativeSheets() : nil' "$sheets" || { echo "NativeSheets is not gated by the build switch"; bad=1; }
  grep -q 'response.isForMainFrame' "$sheets" || { echo "response policy does not check the main frame"; bad=1; }
  grep -q 'DownloadRule.isAttachment' "$sheets" || { echo "response policy does not require an attachment"; bad=1; }
  grep -q 'OriginRule.isTill' "$sheets" || { echo "download policy does not check the till origin"; bad=1; }
  grep -q 'action.sourceFrame.isMainFrame' "$sheets" || { echo "action policy does not check the source frame"; bad=1; }
  grep -q 'webView?.url' "$sheets" || { echo "download policy compares against a fixed origin, not the current page"; bad=1; }
  # Bridges
  local f
  for f in "$share" "$prnt"; do
    grep -q 'WKScriptMessageHandlerWithReply' "$f" || { echo "$f has no reply channel"; bad=1; }
    grep -q 'frameInfo.isMainFrame' "$f" || { echo "$f answers sub-frames"; bad=1; }
    grep -q 'OriginRule.matches' "$f" || { echo "$f does not check the till origin"; bad=1; }
    grep -q 'webView.url' "$f" || { echo "$f checks a fixed origin, not the web view's current page"; bad=1; }
    grep -q 'weak var webView' "$f" || { echo "$f holds the web view strongly (retain cycle)"; bad=1; }
  done
  grep -q 'static let name = "utShare"' "$share" || { echo "share bridge name is not utShare"; bad=1; }
  grep -q 'static let name = "utPrint"' "$prnt" || { echo "print bridge name is not utPrint"; bad=1; }
  grep -q 'PrintRule.canPrint' "$prnt" || { echo "print bridge does not ask PrintRule"; bad=1; }
  grep -q 'info.jobName = "Universal Till"' "$(dirname "$prnt")/SheetPresenter.swift" || { echo "print job name is not a constant"; bad=1; }
  # Web side
  grep -q 'messageHandlers.utShare' "$js" || { echo "inline-actions.js does not call utShare"; bad=1; }
  grep -q 'messageHandlers.utPrint' "$js" || { echo "inline-actions.js does not call utPrint"; bad=1; }
  grep -q 'DownloadRule.safeFilename' "$dl" || { echo "download destination name is not sanitised"; bad=1; }
  return "$bad"
}

web="$ROOT/ios/UniversalTill/TillWebView.swift"
sheets="$ROOT/ios/UniversalTill/Shell/NativeSheets.swift"
share="$ROOT/ios/UniversalTill/Shell/ShareBridge.swift"
prnt="$ROOT/ios/UniversalTill/Shell/PrintBridge.swift"
js="$ROOT/web/public/inline-actions.js"  # guard-sandbox:allow read-only; mutations go to copies in $tmp
dl="$ROOT/ios/UniversalTill/Shell/DownloadCoordinator.swift"
if ! check "$web" "$sheets" "$share" "$prnt" "$js" "$dl"; then
  echo "FAIL: iOS native sheets wiring"
  exit 1
fi

# Self-test: each broken fixture must fail.
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
n=0
for spec in \
  'web|s/NativeSheets.makeIfEnabled()/NativeSheets()/' \
  'web|s/sheets?.install(on:/_ = (on:/' \
  'web|s/sheets?.policy(for: action)/nil/' \
  'web|s/sheets?.policy(for: navigationResponse) == .download/false/' \
  'web|s/decisionHandler(navigationResponse.canShowMIMEType ? .allow : .cancel)/decisionHandler(.allow)/' \
  'web|s/webView.startDownload(using: action.request)/webView.startDownload(using: URLRequest(url: url))/' \
  'web|s/self?.sheets?.adopt(download)/_ = download/g' \
  'sheets|s/contentWorld: .page, name: ShareBridge.name/contentWorld: .defaultClient, name: ShareBridge.name/' \
  'sheets|s/contentWorld: .page, name: PrintBridge.name/contentWorld: .defaultClient, name: PrintBridge.name/' \
  'sheets|s/NativeSheetsFeature.isEnabled(info: info) ? NativeSheets() : nil/NativeSheets()/' \
  'sheets|s/response.isForMainFrame/true/' \
  'sheets|s/DownloadRule.isAttachment/DownloadRule.isAtt/' \
  'sheets|s/action.sourceFrame.isMainFrame/true/' \
  'sheets|s/OriginRule.isTill/OriginRule.isNothing/g' \
  'share|s/frameInfo.isMainFrame/true/' \
  'share|s/OriginRule.matches/OriginRule.nothing/' \
  'share|s/weak var webView/var webView/' \
  'share|s/static let name = "utShare"/static let name = "share"/' \
  'prnt|s/frameInfo.isMainFrame/true/' \
  'prnt|s/OriginRule.matches/OriginRule.nothing/' \
  'prnt|s/PrintRule.canPrint/PrintRule.can/' \
  'prnt|s/static let name = "utPrint"/static let name = "print"/' \
  'js|s/messageHandlers.utShare/messageHandlers.share/g' \
  'js|s/messageHandlers.utPrint/messageHandlers.print/g' \
  'dl|s/DownloadRule.safeFilename/String/'; do
  n=$((n + 1))
  which="${spec%%|*}" expr="${spec#*|}"
  cp "$web" "$tmp/web$n"; cp "$sheets" "$tmp/sheets$n"; cp "$share" "$tmp/share$n"
  cp "$prnt" "$tmp/prnt$n"; cp "$js" "$tmp/js$n"; cp "$dl" "$tmp/dl$n"
  # SheetPresenter sits beside the print bridge for the job-name check.
  mkdir -p "$tmp/d$n"; cp "$tmp/prnt$n" "$tmp/d$n/PrintBridge.swift"; cp "$(dirname "$prnt")/SheetPresenter.swift" "$tmp/d$n/"
  sed "$expr" "$tmp/$which$n" >"$tmp/edit$n" && mv "$tmp/edit$n" "$tmp/$which$n"
  [ "$which" = prnt ] && cp "$tmp/prnt$n" "$tmp/d$n/PrintBridge.swift"
  if check "$tmp/web$n" "$tmp/sheets$n" "$tmp/share$n" "$tmp/d$n/PrintBridge.swift" "$tmp/js$n" "$tmp/dl$n" >/dev/null; then
    echo "FAIL: self-test fixture $n ($spec) was not caught"
    exit 1
  fi
done

echo "ios-native-sheets: OK"
