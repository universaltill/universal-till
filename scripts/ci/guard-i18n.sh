#!/usr/bin/env bash
#
# Enforces multilingual UI (docs reference/coding-standards.md):
#   1. Every {{ T "key" }} (or {{ TM "key" … }}) used in a template must
#      exist in web/locales/en.json.
#   2. en.json is the only required locale (ADR-0160 section 2). Other
#      locale files may lack keys or carry orphans: warning only.
#   3. No Go-side literal replaces a template's own job: a raw English string
#      written straight to an HTTP response (w.Write/fmt.Fprintf(w, ...)) is
#      invisible to checks 1-2 above, which only ever look at web/ui/*.html
#      (found ut-docs#19 — /api/buttons/search's "Type 3+ characters" hint,
#      plus four plugin_api.go status strings, none going through httpx.T).
#   4. No hand-written hx-vals JSON literal replaces {{ jsonVals "k" .V }} —
#      breaks (invalid JSON, or a value escaping the attribute) for any
#      quoted/apostrophe-containing value (ut-docs#19).
#   5. No hardcoded prose literal assigned to .textContent/.innerHTML inside
#      an inline <script> block in web/ui/**/*.html, or anywhere in shipped
#      JS under web/public/**/*.js (excluding web/public/vendor/, third-party
#      code we don't own) — invisible to checks 1-2 (template-only) and
#      check 3 (Go-response-only) alike (ut-docs#205). The web/public/ half
#      of this glob closed ut-docs#453's follow-up gap: this check used to
#      scan only web/ui/**/*.html, and a live instance of the same bug class
#      shipped in web/public/app.js until it was migrated to source its
#      strings from server-rendered data-* attributes instead. Also catches
#      a literal in a ternary branch (`.textContent = ok ? "Saved" :
#      "Failed"`) and a literal returned from inside a `.map(...)` callback
#      whose result feeds .innerHTML — both invisible to the original
#      direct-assignment-only regex, which only ever looked right after the
#      `=` sign. The tag-stripping step (now the shared strip_markup
#      helper) also now recognises a truncated open tag with no closing
#      `>` — the shape a .map() callback's first concatenated literal
#      segment regularly is — without over-eating a genuine "<" that
#      shows up in real prose (ut-docs#2423).
#   6. No hardcoded prose literal assigned straight to pos.Basket.ToastMessage
#      (the sale screen's single notification field, ut-docs#213) — invisible
#      to check 3, which only scans literals passed directly to
#      w.Write/fmt.Fprint*, not a struct-field assignment (ut-docs#237: five
#      real cases shipped in pos_api.go until #213 localized them; nothing
#      stopped a sixth from shipping the same way).
#   7. Every string-literal key argument passed to httpx.RenderError,
#      common.LocalizedError, common.LogAndLocalizedError or httpx.T itself
#      must resolve in en.json (ut-docs#1461) — checks 1-2 only validate
#      template {{ T "key" }} usage, so a typo'd key built in Go and handed
#      to one of these call shapes was invisible to any check and silently
#      fell back to rendering the raw key text at runtime.
#   8. Every locale value's format/template verbs (%d, %s, {{name}}, {0}, ...)
#      must match en.json's for that key (ut-docs#1865) — checks 1-2 only
#      compare key SETS, so a translation could drop/invent/change a verb
#      while keeping the same key and every check above stays green. This
#      also covers the COUNT of literal %% occurrences (ut-docs#1873) — the
#      verb-token extraction discards %% as "not a verb" (correctly — it
#      never consumes an argument), but a translator dropping one of a
#      pair's `%` characters (`"50%% off"` -> `"50% off"`) shifts what the
#      following real verb even parses as to Go's fmt parser without
#      changing the extracted verb-token list at all, so it shipped green
#      before this count check existed.
#      setCustomValidity("...") is the same class (review 1220 S3): its
#      literal is the browser's invalid-field bubble text.
#   9. No locale file (web/locales/*.json, en.json included) may define the
#      same top-level key twice (ut-docs#1872). Every check above, plus this
#      script's own `keys()` helper, parses these files with plain
#      `json.load`, which silently keeps only the LAST of a duplicated key —
#      real precedent: two lanes each independently added the same five keys
#      to a language pack's locale file at a different point in the file,
#      git merged both additions with no conflict, and every guard (this one
#      included, pre-fix) reported clean because the parser had already
#      thrown one copy away before any check ever saw the data. This check
#      reads the raw key/value PAIR list instead of the parsed object, so a
#      duplicate is visible before anything discards it.
# Fails CI so a new page/string can't ship without its English source.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"

BASE="web/locales/en.json"
[ -f "$BASE" ] || { echo "guard-i18n: $BASE missing" >&2; exit 1; }

python3 - <<'PY'
import glob, json, re, sys

fail = False

def keys(path):
    return set(json.load(open(path)).keys())

base = keys("web/locales/en.json")

# 1. template T "key" usage must resolve in the base locale. TM (a
#    MessageFormat key, ut-docs#4373) is checked the same way.
used = set()
for f in glob.glob("web/ui/**/*.html", recursive=True):
    used |= set(re.findall(r'\{\{-?\s*TM?\s+"([^"]+)"', open(f).read()))
# Go-side menu labels (nav.*) live in the base menu; assume any nav.* is used.
missing = sorted(k for k in used if k not in base)
if missing:
    fail = True
    print("guard-i18n: template keys missing from en.json:")
    for k in missing:
        print("  -", k)

# 2. non-English locale files are OPTIONAL (ADR-0160 section 2: code merges
#    with English only; other languages come from Weblate/signed bundles).
#    A key-set difference against en.json is a non-blocking warning only.
for path in sorted(glob.glob("web/locales/*.json")):
    if path.endswith("en.json"):
        continue
    ks = keys(path)
    only_base = sorted(base - ks)
    only_loc = sorted(ks - base)
    if only_base or only_loc:
        print(f"guard-i18n: warning (non-blocking): {path} differs from en.json: "
              f"{len(only_base)} missing, {len(only_loc)} orphan (translations arrive via Weblate)")
        for k in only_base[:20]:
            print("  missing:", k)
        for k in only_loc[:20]:
            print("  orphan :", k)

# 3. Go-side hardcoded user-facing strings (ut-docs#19): a string literal
#    passed directly as the body of an HTTP response write is invisible to
#    checks 1-2, which only scan web/ui/*.html. Heuristic, deliberately
#    narrow to keep false positives near zero: only literal double-quoted
#    strings (not backtick raw strings, not a variable built up elsewhere)
#    passed directly as the argument to w.Write([]byte("...")),
#    fmt.Fprintf/Fprint/Fprintln(w, "...") on the SAME line -- calls this
#    codebase uses specifically to write an HTML/HTMX-fragment response body
#    (not http.Error, not a JSON "message" field -- both already established
#    elsewhere in this codebase as not going through T(), a separate,
#    knowingly-deferred class, not this guard's scope) -- and only literals
#    that look like actual prose (two adjacent alphabetic words), so a
#    content-type string, a single technical token, or a single-word status
#    like "Saved" never flags (a real gap, not a false-positive risk: the
#    heuristic trades recall for near-zero false positives on a first pass,
#    same tradeoff every regex-based guard in this repo makes). Genuinely
#    catches only the shape of bug this card found, not every way a string
#    could evade a line-based regex -- a real audit still needs a human
#    occasionally, this just keeps the exact class found here from
#    regressing silently. A reviewed exception can be marked `// i18n:ignore`
#    on the same line.
#
#    On the http.Error exemption specifically -- why it's still open, not
#    narrowed (ut-docs#316, continued by ut-docs#893): the two most-repeated
#    http.Error literals ("manager or admin required"/"invalid upload" and
#    their variants, ~40 sites), 22 of catalog/handlers.go's 26
#    err.Error()-to-the-operator sites, and (ut-docs#893's first batch) all
#    26 remaining http.Error sites in audit_page.go, basket_page.go,
#    external_api.go, invoice_page.go (25 http.Error sites plus one
#    fmt.Fprintf-rendered err.Error() leak at /api/invoices/issue's 409
#    branch), journal_page.go, order_status.go, pending_pairings.go,
#    receipt_designer.go, sync_admin.go and sync_assets.go/sync_sales.go
#    now go through common.LocalizedError/LogAndLocalizedError (translated,
#    never raw Go/SQL text or an internal ID) -- the remaining 4 sites in
#    catalog/handlers.go are deliberately untouched, clean hand-written
#    validation errors, not this defect class. But ~294 more sites are NOT
#    yet swept, in two classes (2026-08-23 review of #893's first batch
#    found the original estimate here under-counted the second class by
#    ~101 sites -- corrected):
#    - ~63 more raw err.Error()-to-the-operator leaks, in backup_api.go,
#      buttons_api.go, eod_api.go, import_page.go, issue_report_page.go,
#      pairing_api.go, plugin_api.go, plugin_settings_page.go, pos_api.go,
#      refund_page.go, settings_page.go, sync_api.go and tax_codes_page.go
#      (same 13 files as before -- this class is fully scoped to them).
#    - ~231 one-off hardcoded-literal http.Error sites: ~130 more spread
#      across those same 13 files, plus ~101 in ~23 further files this
#      sweep hasn't touched at all (users_page.go, self_order_shop.go,
#      permission_settings_page.go, setup_page.go, auth_page.go,
#      registers_page.go, kitchen_stations_page.go, update_api.go,
#      translations_page.go, tables_page.go, pos_modifiers_api.go,
#      locations_page.go, plugin_page.go, order_tracking.go, help_page.go,
#      promotions_page.go, print_api.go, plugins_store_page.go,
#      plugins_page.go, my_reports_page.go, discovery_api.go,
#      country_settings_page.go).
#    Narrowing this exemption today would fail CI on all of them at once,
#    well past what one card's diff should carry. The remaining sweep
#    stays tracked as ut-docs#893 rather than left implicit.
call_re = re.compile(
    r'(?:w\.Write\(\[\]byte\(|fmt\.Fprintf\(\s*w,\s*|fmt\.Fprint(?:ln)?\(\s*w,\s*)"((?:[^"\\]|\\.)*)"'
)
prose_re = re.compile(r'[A-Za-z]{2,}\s+[A-Za-z]{2,}')

go_hits = []
for f in sorted(glob.glob("internal/**/*.go", recursive=True)):
    if f.endswith("_test.go"):
        continue
    for i, line in enumerate(open(f, encoding="utf-8").read().splitlines(), 1):
        if "i18n:ignore" in line:
            continue
        for m in call_re.finditer(line):
            literal = m.group(1).replace('\\"', '"')
            if prose_re.search(literal):
                go_hits.append((f, i, literal))

if go_hits:
    fail = True
    print("guard-i18n: hardcoded user-facing strings in Go HTTP responses (route through httpx.T):")
    for f, i, literal in go_hits:
        print(f"  {f}:{i}: {literal!r}")

# 4. Hand-written hx-vals JSON literals (ut-docs#19): the exact shape of bug
#    this card fixed in 6 templates -- hx-vals='{"k":"{{ .V }}"}' instead of
#    hx-vals='{{ jsonVals "k" .V }}' -- breaks (invalid JSON, or a value
#    escaping the attribute) for any quoted/apostrophe-containing value.
#    A plain grep can't tell a genuinely-safe hardcoded-constant hx-vals
#    (e.g. basket.html's {"order_type":"takeaway"}, no template action
#    inside) from an unsafe one: flag only an hx-vals value that starts with
#    a literal JSON-object skeleton ({" ...) -- as opposed to starting with
#    the {{ jsonVals ... }} template action itself, the already-fixed
#    pattern -- AND still contains a {{ ... }} action somewhere inside it
#    (a raw field interpolated into that hardcoded skeleton).
hxvals_re = re.compile(r"hx-vals='([^']*)'")
hxvals_hits = []
for f in sorted(glob.glob("web/ui/**/*.html", recursive=True)):
    for i, line in enumerate(open(f, encoding="utf-8").read().splitlines(), 1):
        if "i18n:ignore" in line:
            continue
        for m in hxvals_re.finditer(line):
            val = m.group(1)
            if val.startswith('{"') and "{{" in val:
                hxvals_hits.append((f, i, line.strip()))

if hxvals_hits:
    fail = True
    print("guard-i18n: hand-written hx-vals JSON literal (use {{ jsonVals \"k\" .V }} instead):")
    for f, i, line in hxvals_hits:
        print(f"  {f}:{i}: {line}")

# 5. Hardcoded inline-JS status text (ut-docs#205): a <script> block inside a
#    web/ui page/partial can set .textContent/.innerHTML to a raw English
#    literal -- invisible to checks 1-2 (template-only) and check 3
#    (Go-response-only). Same prose heuristic as check 3 (near-zero false
#    positives over exhaustive recall), applied to the assigned literal
#    after stripping any HTML tags out of it first: without stripping, a
#    literal that's actually a markup skeleton being built up in JS (e.g.
#    innerHTML = '<ul style="list-style:none; ...">') false-positives on
#    attribute-name pairs like "ul style" that aren't prose at all; with
#    stripping, that false positive disappears while a literal that's a
#    real user-facing string wrapped in a tag (e.g.
#    '<p class="muted">No matches.</p>') still correctly flags on "No
#    matches." A reviewed exception (existing debt not in a given card's
#    migration scope) is the same same-line `i18n:ignore` used above.
#    ut-docs#918 review finding 3: renderNotice(el, level, text) (app.js,
#    ut-docs#213/#238/#918) is a second way a literal can reach the same
#    .pos-notice surface without ever touching .textContent/.innerHTML
#    directly -- the jsassign_re above is blind to it, which would have let
#    the two pre-existing i18n:ignore literals on settings.html:666/668
#    silently stop being enforced the moment #918 moved them behind
#    renderNotice(). Same prose heuristic, applied to renderNotice's 3rd
#    (text) argument.
jsassign_re = re.compile(r'''\.(?:textContent|innerHTML)\s*=\s*(['"])((?:(?!\1)[^\\]|\\.)*)\1''')
# Review 1220 S3: a literal handed to setCustomValidity() is the text of the
# browser's "invalid field" bubble, shown to the user like any .textContent.
# osk.js shipped one inside a nested ternary fallback, so every quoted literal
# after `setCustomValidity(` on the line is judged, whatever the expression
# shape around it.
customvalidity_re = re.compile(r'setCustomValidity\((.*)')
quoted_literal_re = re.compile(r'''(['"])((?:(?!\1)[^\\]|\\.)*)\1''')
rendernotice_re = re.compile(r'''renderNotice\([^,]+,\s*['"][a-z]+['"]\s*,\s*(['"])((?:(?!\1)[^\\]|\\.)*)\1''')
tag_re = re.compile(r'<[^>]*>')

def strip_markup(literal):
    # ut-docs#2423: a literal built via string concatenation (`'<button
    # type="button" data-x="' + esc(y) + '">'`) is regularly only a
    # PARTIAL open tag once the regex above has isolated just one segment
    # of it -- it has no closing `>` for tag_re to anchor on, so its bare
    # attribute names (`type button`, `data cust pick`) read as prose.
    # Treat an unmatched-open-tag literal as if it were closed before
    # stripping, the same way a complete tag already strips cleanly. Only
    # when the trailing unmatched `<` is actually tag-shaped (followed by
    # a letter/slash/bang, no `>` before the literal ends) -- independent
    # review (ut-docs#2423) caught the naive `count('<') > count('>')`
    # version silently swallowing a genuine "<" in real prose, e.g.
    # "Discount < 5 percent is not allowed": that trailing "< 5 percent
    # is not allowed" isn't a tag at all, so closing it consumed the rest
    # of the sentence and the finding vanished.
    if re.search(r'<[A-Za-z/!][^>]*$', literal):
        literal = literal + '>'
    return tag_re.sub(' ', literal)

# ut-docs#2423: jsassign_re above only matches a literal appearing
# directly as the RHS of .textContent/.innerHTML =, so two other shapes
# were invisible to it:
#   - a ternary whose branch is a raw literal (`.textContent = ok ?
#     "Saved" : "Failed"` -- the RHS right after `=` is `ok`, not a
#     quote, so jsassign_re never matches at all);
#   - a literal returned from inside a `.map(...)` callback whose RESULT
#     feeds .innerHTML (`.innerHTML = list.map(function (c) { return
#     "<div>No results</div>"; }).join("")` -- the RHS right after `=`
#     is `list`, and the literal itself is usually on a different line
#     entirely, inside the callback body).
# Same narrow, line-based heuristic as the rest of this check: near-zero
# false positives over exhaustive recall.
ternary_assign_re = re.compile(r'\.(?:textContent|innerHTML)\s*=\s*[^;\n]*\?[^;\n]*:[^;\n]*')
ternary_literal_re = re.compile(r'''[?:]\s*(['"])((?:(?!\1)[^\\]|\\.)*)\1''')
map_assign_re = re.compile(r'\.(?:textContent|innerHTML)\s*=\s*[^;\n]*\.map\(')
map_arrow_literal_re = re.compile(
    r'''\.map\(\s*(?:function\s*\([^)]*\)\s*\{?\s*return\s+|[^=\n]*=>\s*)(['"])((?:(?!\1)[^\\]|\\.)*)\1'''
)
map_return_re = re.compile(r'''return\s+(['"])((?:(?!\1)[^\\]|\\.)*)\1''')
# Matches only the callback's own closing brace, not also requiring the
# immediately-following `)` on the same line -- independent review
# (ut-docs#2423) found real close styles (`}, this).join(...)`,
# `}.bind(this)).join(...)`, or the `)` on its own next line) that
# `^\s*\}\)` doesn't match, letting the bounded scan below run past the
# callback entirely and flag an unrelated function's own `return "...";`
# a false positive with a confusing message pointing at code nowhere near
# .innerHTML/.textContent. `^\s*\}` is a strict superset, so it can only
# stop the scan EARLIER, never later -- it can't introduce a new miss.
map_close_re = re.compile(r'^\s*\}')
MAP_SCAN_LINES = 40  # bounded lookahead past a multi-line .map() callback's open brace

jsassign_files = sorted(glob.glob("web/ui/**/*.html", recursive=True)) + sorted(
    f for f in glob.glob("web/public/**/*.js", recursive=True)
    if not f.startswith("web/public/vendor/")
)
jsassign_hits = []
for f in jsassign_files:
    lines = open(f, encoding="utf-8").read().splitlines()
    for idx, line in enumerate(lines):
        i = idx + 1
        if "i18n:ignore" in line:
            continue
        cv = customvalidity_re.search(line)
        if cv:
            for lm in quoted_literal_re.finditer(cv.group(1)):
                if prose_re.search(strip_markup(lm.group(2))):
                    jsassign_hits.append((f, i, lm.group(2)))
        for m in list(jsassign_re.finditer(line)) + list(rendernotice_re.finditer(line)):
            literal = m.group(2)
            stripped = strip_markup(literal)
            if prose_re.search(stripped):
                jsassign_hits.append((f, i, literal))

        tm = ternary_assign_re.search(line)
        if tm:
            for lm in ternary_literal_re.finditer(tm.group(0)):
                literal = lm.group(2)
                stripped = strip_markup(literal)
                if prose_re.search(stripped):
                    jsassign_hits.append((f, i, literal))

        if map_assign_re.search(line):
            am = map_arrow_literal_re.search(line)
            if am:
                literal = am.group(2)
                stripped = strip_markup(literal)
                if prose_re.search(stripped):
                    jsassign_hits.append((f, i, literal))
            elif line.rstrip().endswith('{'):
                # Multi-line callback body -- scan forward (bounded) for
                # `return "...";` until the callback/map call visibly
                # closes. Only entered for the braced-body shape (the
                # line ends with `{`), never for an already-fully-matched
                # single-line arrow above, to keep the lookahead from
                # wandering into unrelated code when there's nothing left
                # to find.
                for j in range(idx + 1, min(idx + 1 + MAP_SCAN_LINES, len(lines))):
                    jline = lines[j]
                    if "i18n:ignore" not in jline:
                        for rm in map_return_re.finditer(jline):
                            literal = rm.group(2)
                            stripped = strip_markup(literal)
                            if prose_re.search(stripped):
                                jsassign_hits.append((f, j + 1, literal))
                    if map_close_re.match(jline):
                        break

if jsassign_hits:
    fail = True
    print("guard-i18n: hardcoded user-facing string in inline <script> (route through a template-populated JS lookup, e.g. bugreport_panel.html's `var T = {...}` pattern):")
    for f, i, literal in jsassign_hits:
        print(f"  {f}:{i}: {literal!r}")

# 6. Go-side ToastMessage literal assignments (ut-docs#237): a raw English
#    string assigned straight to pos.Basket.ToastMessage (the sale screen's
#    single notification field, ut-docs#213) is invisible to check 3 above,
#    which only scans literals passed directly to w.Write/fmt.Fprint* — a
#    struct-field assignment is a different shape entirely, and Go has two
#    idiomatic syntaxes for it: `b.ToastMessage = "..."` and a composite
#    literal's `ToastMessage: "..."` key. Same narrow, low-false-positive
#    heuristic as check 3: only a literal double-quoted string assigned
#    directly (either syntax) or passed as a literal Sprintf format string
#    on the same line (ToastMessage: fmt.Sprintf("...", ...)) can match —
#    an httpx.T(...) call (e.g. pos_api.go:846) or a plain identifier (the
#    msg/toast/message variables this codebase already threads through from
#    a caller that itself used httpx.T, e.g. pos_api.go:657, hold_api.go:136,
#    self_order_shop.go:462, pos_modifiers_api.go:122) never matches, so
#    those don't need re-auditing here. Only prose literals (same
#    two-adjacent-word heuristic as check 3) flag. A reviewed exception can
#    be marked `// i18n:ignore` on the same line.
toast_re = re.compile(
    r'\bToastMessage\s*[:=]\s*(?:fmt\.Sprintf\(\s*)?"((?:[^"\\]|\\.)*)"'
)
toast_hits = []
for f in sorted(glob.glob("internal/**/*.go", recursive=True)):
    if f.endswith("_test.go"):
        continue
    for i, line in enumerate(open(f, encoding="utf-8").read().splitlines(), 1):
        if "i18n:ignore" in line:
            continue
        for m in toast_re.finditer(line):
            literal = m.group(1).replace('\\"', '"')
            if prose_re.search(literal):
                toast_hits.append((f, i, literal))

if toast_hits:
    fail = True
    print("guard-i18n: hardcoded literal assigned to ToastMessage (route through httpx.T):")
    for f, i, literal in toast_hits:
        print(f"  {f}:{i}: {literal!r}")

# 7. Go-side i18n key literals passed to httpx.RenderError,
#    common.LocalizedError, common.LogAndLocalizedError, and httpx.T must
#    resolve in en.json (ut-docs#1461, follow-up from #1455's review).
#    Checks 1-2 above only validate template {{ T "key" }} usage; a
#    msgKey/key argument built in Go and passed as a string literal to one
#    of these four call shapes was invisible to any check, so a typo'd key
#    silently fell back to rendering the raw key text at runtime -- most
#    visibly on RenderError's full-page kiosk error screen, where the
#    typo'd key becomes the page's entire heading and body. Only a literal
#    double-quoted string argument can be verified statically; a key built
#    from a variable/expression (e.g. a classifyTenderError(err) helper, or
#    a plugin's entry.Label) can't be, and is silently skipped rather than
#    reported -- this narrows to what a static pass can actually prove,
#    same tradeoff as every other check in this script.
#
#    Argument parsing is paren/string-aware, not a plain comma split: a
#    real call site here passes a nested call as the locale argument (e.g.
#    httpx.T(httpx.ResolveLocale(w, r), "some.key")), and naively treating
#    the first comma as the argument boundary misreads that inner comma.
#    Every real call site found here is single-line; a call whose argument
#    list wraps onto a second line can't be verified by this pass (known
#    gap, same class as check 5's web/public/ note above) and is skipped,
#    not reported as missing.
def split_args(s):
    args, depth, cur, i, in_str = [], 0, [], 0, False
    while i < len(s):
        c = s[i]
        if in_str:
            cur.append(c)
            if c == '\\' and i + 1 < len(s):
                cur.append(s[i + 1])
                i += 2
                continue
            if c == '"':
                in_str = False
        elif c == '"':
            in_str = True
            cur.append(c)
        elif c in '([{':
            depth += 1
            cur.append(c)
        elif c in ')]}':
            depth -= 1
            cur.append(c)
        elif c == ',' and depth == 0:
            args.append(''.join(cur))
            cur = []
        else:
            cur.append(c)
        i += 1
    if cur:
        args.append(''.join(cur))
    return [a.strip() for a in args]

def literal_key(arg):
    m = re.fullmatch(r'"((?:[^"\\]|\\.)*)"', arg)
    return m.group(1).replace('\\"', '"') if m else None

# (prefix, index of the key argument, 0-based -- None means "work it out
# from the argument count", see bare T( below)
CALL_SPECS = [
    ("httpx.RenderError(", 3),           # w, r, status, msgKey, err
    ("common.LocalizedError(", 3),       # w, r, status, key
    ("common.LogAndLocalizedError(", 3), # w, r, status, key, logTag, err
    ("httpx.T(", 1),                     # locale, key
    ("T(", None),
]
# Bare T( (no "httpx."/other package qualifier) has two real shapes in this
# codebase, and both matter: internal/httpx's own definition calls itself as
# T(locale, key) (2 args); several handlers (import_page.go,
# catalog/handlers.go, invoice_page.go) bind a *locale* up front and build a
# single-argument closure -- `T := funcs["T"].(func(string) string)` or
# `T := func(k string) string { return httpx.T(locale, k) }` -- then call it
# as T(key) (1 arg) dozens of times each. An earlier version of this check
# only looked for the 2-arg shape, and only inside internal/httpx, on the
# theory that "T(" elsewhere would be a different identifier -- independent
# review (ut-docs#1461) found that theory false: it left ~80 real call
# sites across those three files completely unchecked. There is no OTHER
# meaning of a bare, unqualified "T(" call anywhere in this codebase (this
# was confirmed by inspection, not assumed), so this scans every file, and
# picks the key argument by whichever of the two known shapes matches the
# actual argument count -- 1 arg means it's the closure form (key is
# args[0]), 2 means it's httpx's own T(locale, key) (key is args[1]); any
# other count is a shape this check doesn't recognise and is skipped rather
# than guessed at.
BARE_T_RE = re.compile(r'(?<!\.)\bT\(')

key_call_hits = []
for f in sorted(glob.glob("internal/**/*.go", recursive=True)):
    if f.endswith("_test.go"):
        continue
    lines = open(f, encoding="utf-8").read().splitlines()
    for lineno, line in enumerate(lines, 1):
        if "i18n:ignore" in line:
            continue
        for prefix, key_idx in CALL_SPECS:
            start = 0
            while True:
                pos = line.find(prefix, start)
                if pos == -1:
                    break
                start = pos + len(prefix)
                if prefix == "T(" and BARE_T_RE.match(line, pos) is None:
                    continue
                depth, j, in_str = 1, pos + len(prefix), False
                while j < len(line) and depth > 0:
                    c = line[j]
                    if in_str:
                        if c == '\\':
                            j += 1
                        elif c == '"':
                            in_str = False
                    elif c == '"':
                        in_str = True
                    elif c == '(':
                        depth += 1
                    elif c == ')':
                        depth -= 1
                    j += 1
                if depth != 0:
                    continue  # call wraps past this line -- can't verify here
                args = split_args(line[pos + len(prefix):j - 1])
                idx = key_idx
                if idx is None:
                    idx = {1: 0, 2: 1}.get(len(args))
                    if idx is None:
                        continue  # unrecognised bare-T( shape -- can't verify
                if len(args) <= idx:
                    continue
                key = literal_key(args[idx])
                if key is not None and key not in base:
                    key_call_hits.append((f, lineno, prefix.rstrip("("), key))

if key_call_hits:
    fail = True
    print("guard-i18n: Go-side i18n key literal missing from en.json:")
    for f, i, call, k in key_call_hits:
        print(f"  {f}:{i}: {call}(...): {k!r}")

# 8. Printf/template verb parity across locales (ut-docs#1865, found during
#    the ut-docs#1841 review). Checks 1-2 above only compare KEY SETS -- a
#    translation can drop, invent, or change a format specifier while
#    keeping the same key, and every gate above stays green. That is a
#    silent, live-visible bug: an en.json value like
#    "Permanently remove %d inactive product(s) that were never sold." can
#    ship as a locale value missing "%d" entirely and render
#    "...%!d(MISSING)" in production, in the one sentence whose entire job
#    is stating that number (see the linked card for the real dialog this
#    happened to during review).
#
#    Two token dialects appear in this codebase's locale values and both
#    must be checked:
#      - Go fmt verbs: %d, %s, %v, %.2f, %02d, ... and Go's explicit
#        positional form, %[n]verb.
#      - template tokens already used elsewhere: {{name}} and {N}.
#    %% is a literal percent sign, never a verb, and must never appear in
#    the extracted token list on its own account.
#
#    Deliberately NOT supported: the `-`/`+`/` `/`#` printf FLAG characters.
#    These values are translated prose, not literal Go source, and prose
#    routinely contains "%" immediately followed by a flag-shaped
#    character with no fmt.Sprintf behind it at all -- caught for real
#    against this repo's own en.json while writing this check:
#    setup.demo_data.hint's "a 10%-off code" parsed as flag "-" + verb "o"
#    (octal) under a permissive `[-+ 0#]*` flag class, a false positive on
#    ordinary English, not a format string. Every real verb this codebase
#    actually uses (ut-docs#1865's own example is a bare %d) is a width/
#    precision digit run plus a verb letter, never a flag -- so requiring
#    a digit or verb letter immediately after `%` (no flag class at all)
#    keeps the real shape covered while a coincidental "N%-word" in prose
#    no longer parses as anything. Same recall-for-precision tradeoff this
#    file's other checks already make (see check 3's own header). A
#    trailing `(?![A-Za-z])` on both verb alternatives closes the sibling
#    gap independent review found: without it, "%20den" (Turkish
#    ablative) or "10%off" (no hyphen) still parsed as a verb followed by
#    ordinary letters. Checked against every real locale value in this
#    repo -- zero extractions change.
#
#    ORDER MATTERS, with one deliberate exception: a plain (non-positional)
#    %s/%d/... fills arguments strictly in written order, so two locales
#    that use the same verbs in a different order are formatting DIFFERENT
#    call-site arguments into each slot -- a real bug, not a stylistic
#    reorder, and must fail. The only way a translation may legitimately
#    reorder arguments (some languages need to) is by using Go's explicit
#    positional verbs (%[1]s, %[2]d, ...), which say outright which
#    argument goes where instead of relying on writing order. So: if
#    NEITHER side uses a positional printf verb, the ordered printf-verb
#    lists must match exactly. If EITHER side uses one, both sides' printf
#    verbs must be positional EXCLUSIVELY (a string mixing positional and
#    implicit verbs can't be safely verified by this check and is treated
#    as a mismatch rather than guessed at) and are then compared by
#    explicit index -> verb shape, order-independent -- a dropped,
#    invented, or changed verb at a given argument index still fails; only
#    the writing order is exempt. Template tokens ({{name}}/{N}) are a
#    SEPARATE dialect from printf verbs and are always compared as their
#    own ordered list regardless of what the printf side is doing --
#    independent review found that treating them as one pool made a verb
#    at a template-token argument index required, which no translation
#    (not even a byte-for-byte copy of en.json) could ever satisfy.
#    ICU MessageFormat values (ut-docs#4480, ADR-0160 §8): when the en value
#    holds a complex argument ({n, plural|select|selectordinal|number ...}),
#    the verb regex below is the wrong tool -- a plural's branch SET differs
#    per language (Arabic has six, English two) and a branch body that is only
#    a digit ({2}) or only an argument ({{n}}) reads as a template token. Such
#    a key is compared across locales by ICU ARGUMENT NAME + TYPE instead: the
#    locale value must parse as ICU (balanced braces, apostrophe quoting) and
#    yield the same name -> type map as en. Non-ICU values keep the verb logic.
verb_re = re.compile(
    r'%%'
    r'|%\[(\d+)\]\d*(?:\.\d+)?[vTtbcdoOqxXUeEfFgGspw](?![A-Za-z])'
    r'|%\d*(?:\.\d+)?[vTtbcdoOqxXUeEfFgGspw](?![A-Za-z])'
    r'|\{\{[^{}]*\}\}'
    r'|\{\d+\}'
)

def verb_tokens(s):
    # (token_text, explicit_index_or_None, is_template) -- skips the %%
    # literal. is_template distinguishes {{..}}/{N} from printf verbs so
    # the two dialects are never compared against each other.
    out = []
    for m in verb_re.finditer(s):
        tok = m.group(0)
        if tok == '%%':
            continue
        if tok.startswith('{'):
            out.append((tok, None, True))
        else:
            out.append((tok, int(m.group(1)) if m.group(1) else None, False))
    return out

def verb_shape(tok):
    # strip the "[n]" so a positional and non-positional verb of the same
    # shape compare equal once matched up by index.
    return re.sub(r'^%\[\d+\]', '%', tok)

def printf_tokens(toks):
    return [(t, idx) for t, idx, is_tmpl in toks if not is_tmpl]

def template_tokens(toks):
    return [t for t, _, is_tmpl in toks if is_tmpl]

def mixes_positional_and_implicit(a_pf, b_pf):
    a_pos = any(idx is not None for _, idx in a_pf)
    b_pos = any(idx is not None for _, idx in b_pf)
    def fully_positional(toks):
        return bool(toks) and all(idx is not None for _, idx in toks)
    return (a_pos or b_pos) and not (fully_positional(a_pf) and fully_positional(b_pf))

def percent_literal_count(s):
    # Count of literal %% occurrences (ut-docs#1873). verb_tokens() already
    # extracts these via the same regex but discards them ("not a verb");
    # counting them separately catches a dropped/invented %% that leaves
    # the real verb-token list unchanged but still corrupts the string for
    # Go's fmt parser (see check 8's header comment for the concrete case).
    return sum(1 for m in verb_re.finditer(s) if m.group(0) == '%%')

def verbs_match(a, b):
    a_toks, b_toks = verb_tokens(a), verb_tokens(b)
    if percent_literal_count(a) != percent_literal_count(b):
        return False
    if template_tokens(a_toks) != template_tokens(b_toks):
        return False
    a_pf, b_pf = printf_tokens(a_toks), printf_tokens(b_toks)
    a_pos = any(idx is not None for _, idx in a_pf)
    b_pos = any(idx is not None for _, idx in b_pf)
    if not a_pos and not b_pos:
        return [t for t, _ in a_pf] == [t for t, _ in b_pf]
    if mixes_positional_and_implicit(a_pf, b_pf):
        return False
    a_map = {idx: verb_shape(t) for t, idx in a_pf}
    b_map = {idx: verb_shape(t) for t, idx in b_pf}
    return a_map == b_map

icu_complex_re = re.compile(r'\{\s*[^\s,{}]+\s*,\s*(?:plural|select|selectordinal|number)\b')

PLURAL_CATEGORIES = {"zero", "one", "two", "few", "many", "other"}

def is_icu(s):
    return icu_complex_re.search(s) is not None

class IcuError(ValueError):
    pass

def icu_args(text):
    # name -> frozenset of types (plain/plural/select/selectordinal/number/...)
    # for every argument in an ICU message; raises IcuError on a malformed
    # one. A plain {n} use of a name that is ALSO a complex argument (a branch
    # body of "{n}") is dropped: it is the same argument, not a second one.
    found = {}
    pos = [0]
    n = len(text)

    def skip_ws():
        while pos[0] < n and text[pos[0]] in " \t\r\n":
            pos[0] += 1

    def message(depth):
        # Parses until a closing "}" of an enclosing argument (depth > 0,
        # consumed by the caller) or end of text (depth == 0).
        while pos[0] < n:
            c = text[pos[0]]
            if c == "'":
                nxt = text[pos[0] + 1] if pos[0] + 1 < n else ""
                if nxt == "'":
                    pos[0] += 2
                elif nxt in ("{", "}", "#"):
                    pos[0] += 1
                    while True:
                        if pos[0] >= n:
                            raise IcuError("unterminated apostrophe quote")
                        if text[pos[0]] == "'":
                            if pos[0] + 1 < n and text[pos[0] + 1] == "'":
                                pos[0] += 2
                                continue
                            pos[0] += 1
                            break
                        pos[0] += 1
                else:
                    pos[0] += 1
            elif c == "{":
                pos[0] += 1
                argument(depth + 1)
            elif c == "}":
                if depth == 0:
                    raise IcuError("unbalanced '}'")
                return
            else:
                pos[0] += 1
        if depth > 0:
            raise IcuError("unbalanced '{'")

    def word():
        start = pos[0]
        while pos[0] < n and text[pos[0]] not in " \t\r\n,{}":
            pos[0] += 1
        return text[start:pos[0]]

    def record(name, typ):
        found.setdefault(name, set()).add(typ)

    def argument(depth):
        skip_ws()
        name = word()
        if not name:
            raise IcuError("argument without a name")
        skip_ws()
        if pos[0] >= n:
            raise IcuError("unbalanced '{'")
        if text[pos[0]] == "}":
            pos[0] += 1
            record(name, "simple")
            return
        if text[pos[0]] != ",":
            raise IcuError(f"expected ',' or '}}' after argument {name!r}")
        pos[0] += 1
        skip_ws()
        typ = word()
        skip_ws()
        if typ in ("plural", "select", "selectordinal"):
            if pos[0] >= n or text[pos[0]] != ",":
                raise IcuError(f"{name!r}: {typ} needs options")
            pos[0] += 1
            skip_ws()
            if typ != "select" and text.startswith("offset:", pos[0]):
                pos[0] += len("offset:")
                skip_ws()
                start = pos[0]
                while pos[0] < n and text[pos[0]].isdigit():
                    pos[0] += 1
                if start == pos[0]:
                    raise IcuError(f"{name!r}: offset needs a number")
                skip_ws()
            options = 0
            seen = set()
            while pos[0] < n and text[pos[0]] != "}":
                sel = word()
                if not sel:
                    raise IcuError(f"{name!r}: expected a selector")
                # Mirror internal/msgfmt: CLDR categories or =N only, no
                # repeats, `other` required -- a value it refuses renders
                # English (ut-docs#4480 review).
                if typ != "select" and sel not in PLURAL_CATEGORIES and not re.fullmatch(r"=\d+", sel):
                    raise IcuError(f"{name!r}: unknown plural category {sel!r}")
                if sel in seen:
                    raise IcuError(f"{name!r}: duplicate branch {sel!r}")
                seen.add(sel)
                skip_ws()
                if pos[0] >= n or text[pos[0]] != "{":
                    raise IcuError(f"{name!r}: selector {sel!r} needs a {{message}}")
                pos[0] += 1
                message(depth)
                pos[0] += 1  # the branch's "}"
                skip_ws()
                options += 1
            if pos[0] >= n:
                raise IcuError("unbalanced '{'")
            if options == 0:
                raise IcuError(f"{name!r}: {typ} has no options")
            if "other" not in seen:
                raise IcuError(f"{name!r}: {typ} needs an `other` branch")
            pos[0] += 1
            record(name, typ)
            return
        if not typ:
            raise IcuError(f"{name!r}: missing argument type")
        if pos[0] < n and text[pos[0]] == ",":
            pos[0] += 1
            level = 0  # optional style, up to the argument's closing "}"
            while pos[0] < n and not (text[pos[0]] == "}" and level == 0):
                if text[pos[0]] == "{":
                    level += 1
                elif text[pos[0]] == "}":
                    level -= 1
                pos[0] += 1
        if pos[0] >= n:
            raise IcuError("unbalanced '{'")
        pos[0] += 1
        record(name, typ)

    message(0)
    out = {}
    for name, types in found.items():
        if len(types) > 1:
            types = types - {"simple"}
        out[name] = frozenset(types)
    return out

def icu_describe(m):
    return {k: "/".join(sorted(v)) for k, v in sorted(m.items())}

def icu_mismatch(base_val, loc_val):
    # None when loc_val is a valid ICU message with en's argument names and
    # types; else a short reason.
    try:
        want = icu_args(base_val)
    except IcuError as e:
        return f"en value is not valid ICU ({e})", None, None
    try:
        got = icu_args(loc_val)
    except IcuError as e:
        return f"locale value is not valid ICU ({e})", icu_describe(want), None
    if want != got:
        return "ICU argument names/types differ", icu_describe(want), icu_describe(got)
    return None


base_values = json.load(open("web/locales/en.json"))
verb_hits = []
icu_hits = []
for path in sorted(glob.glob("web/locales/*.json")):
    if path.endswith("en.json"):
        continue
    loc_values = json.load(open(path))
    for k in sorted(base_values.keys() & loc_values.keys()):
        if is_icu(base_values[k]):
            why = icu_mismatch(base_values[k], loc_values[k])
            if why:
                icu_hits.append((path, k) + why)
            continue
        if not verbs_match(base_values[k], loc_values[k]):
            verb_hits.append((
                path, k, verb_tokens(base_values[k]), verb_tokens(loc_values[k]),
                percent_literal_count(base_values[k]), percent_literal_count(loc_values[k]),
            ))

if icu_hits:
    fail = True
    print("guard-i18n: locale value has a format/template verb mismatch against en.json (ICU message: argument names/types must match en, value must parse as ICU):")
    for path, k, why, want, got in icu_hits:
        print(f"  {path}: {k}: {why}; en args={want} vs {got}")

if verb_hits:
    fail = True
    print("guard-i18n: locale value has a format/template verb mismatch against en.json (dropped, invented, changed, or un-declared reordering):")
    for path, k, a_toks, b_toks, a_pct, b_pct in verb_hits:
        a_list = [t for t, _, _ in a_toks]
        b_list = [t for t, _, _ in b_toks]
        note = ""
        if a_pct != b_pct:
            note = f" (differing count of literal %% occurrences: {a_pct} vs {b_pct})"
        elif mixes_positional_and_implicit(printf_tokens(a_toks), printf_tokens(b_toks)):
            note = " (mixes positional and implicit verbs; use one style consistently on both sides)"
        print(f"  {path}: {k}: en={a_list} vs {b_list}{note}")

# 9. Duplicate keys within a single locale file (ut-docs#1872) -- see the
#    header comment's item 9 for the full why. Reads the raw pair list via
#    object_pairs_hook instead of the parsed dict, so a key defined twice in
#    the same file is visible even though json.load would otherwise keep
#    only the last write and hide it from every check above.
def duplicate_keys(path):
    dupes = []

    def hook(pairs):
        seen = set()
        for k, _ in pairs:
            if k in seen:
                dupes.append(k)
            seen.add(k)
        return dict(pairs)

    with open(path) as f:
        json.load(f, object_pairs_hook=hook)
    return sorted(set(dupes))

dup_hits = []
for path in sorted(glob.glob("web/locales/*.json")):
    dupes = duplicate_keys(path)
    if dupes:
        dup_hits.append((path, dupes))

if dup_hits:
    fail = True
    print("guard-i18n: duplicate key(s) within a single locale file (last write silently wins):")
    for path, dupes in dup_hits:
        for k in dupes:
            print(f"  {path}: {k}")

# 10. Hardcoded page <title> literals (ut-docs#2297): "title" is the
#     template-data key every internal/pages/**/*.go handler sets for
#     web/ui/layouts/*.html's `<title>{{ .title }}</title>` -- a raw English
#     literal there is invisible to checks 1-2 (template-only) and check 3
#     (only catches a literal written straight to the response body, not one
#     placed in the data map T later reads). The established pattern is
#     `httpx.T(httpx.RequestLocale(r), "page.title.<name>")` (or
#     `fmt.Sprintf(httpx.T(...), ...)` for a title with a dynamic suffix,
#     e.g. journal_page.go's receipt number) -- a bare quoted string
#     starting with an uppercase letter is the regression this catches.
#     RECURSIVE (ut-docs#2331): the original glob was
#     `glob.glob("internal/pages/*.go")`, non-recursive, so it never
#     reached a handler package one directory deeper -- exactly how two
#     literals in internal/pages/catalog/handlers.go survived this sweep
#     undetected.
title_hits = []
title_re = re.compile(r'^\s*"title":\s*"[A-Z]')
for f in sorted(glob.glob("internal/pages/**/*.go", recursive=True)):
    if f.endswith("_test.go"):
        continue
    for lineno, line in enumerate(open(f), start=1):
        if "i18n:ignore" in line:
            continue
        if title_re.match(line):
            title_hits.append((f, lineno, line.strip()))

if title_hits:
    fail = True
    print("guard-i18n: hardcoded page <title> literal (use httpx.T(locale, \"page.title.<name>\")):")
    for f, lineno, line in title_hits:
        print(f"  {f}:{lineno}: {line}")

if fail:
    sys.exit(1)
print(f"✓ i18n guard: {len(used)} template keys resolve; en.json is the base (other locales optional); "
      f"no hardcoded Go-side response strings found; no hand-written hx-vals literals found; "
      f"no hardcoded inline-JS status strings found; no hardcoded ToastMessage literals found; "
      f"no missing Go-side i18n key literals found; no format/template verb mismatches found; "
      f"no duplicate keys found; no hardcoded page <title> literals found")
PY
