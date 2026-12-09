package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Mobile shell dependencies (ut-docs#6402). The Android app and the iPhone/
// iPad app ship third-party libraries that are not go.mod modules. The lists
// below are maintained by hand and VERIFIED by -check against the build files
// themselves (read, never written, here): android/app/build.gradle.kts and
// the SwiftPM pins. A new, bumped or removed dependency fails the check until
// this list and its licence text are updated.
//
// Stated limit: DIRECT dependencies only. Transitive Android artifacts
// (Kotlin stdlib, Okio, AndroidX internals) need a Gradle dependency lock,
// which means editing build.gradle.kts; that is tracked on the card.

const (
	gradleFile     = "android/app/build.gradle.kts"
	resolvedFile   = "ios/UniversalTill.xcodeproj/project.xcworkspace/xcshareddata/swiftpm/Package.resolved"
	sectionAndroid = "Android app: direct dependencies"
	sectionIOS     = "iPhone and iPad app"
)

// MobileComponent is a Component plus the page section it belongs to and the
// declaration it accounts for: "group:artifact:version" (Gradle) or
// "identity@version" (SwiftPM pin).
type MobileComponent struct {
	Component
	Section  string
	Declared string
}

const (
	apacheLicence = "tools/gen-licenses/other/apache-2.0.LICENSE"
	stripeLicence = "tools/gen-licenses/other/stripe-terminal.LICENSE"
)

func androidApache(coord, name, version, source string) MobileComponent {
	return MobileComponent{Section: sectionAndroid, Declared: coord + ":" + version, Component: Component{
		Name: name, Version: version, Source: source, Licence: "Apache-2.0", LicenceFiles: []string{apacheLicence}}}
}

// stripeAndroid lists one Stripe Terminal Android artifact; builds names the
// app flavours that ship it (Tap to Pay arm64 builds, the on-reader app).
func stripeAndroid(artifact, builds string) MobileComponent {
	return MobileComponent{Section: sectionAndroid, Declared: "com.stripe:" + artifact + ":6.0.0", Component: Component{
		Name: "Stripe Terminal Android SDK (" + artifact + ", " + builds + ")", Version: "6.0.0",
		Source: "https://github.com/stripe/stripe-terminal-android", Licence: "MIT, subject to the Stripe Terminal Terms",
		LicenceFiles: []string{stripeLicence}}}
}

// MobileComponents is the maintained list. testImplementation and
// androidTestImplementation are not shipped and are never listed.
var MobileComponents = []MobileComponent{
	androidApache("androidx.activity:activity-ktx", "AndroidX Activity KTX", "1.9.3", "https://developer.android.com/jetpack/androidx"),
	androidApache("androidx.appcompat:appcompat", "AndroidX AppCompat", "1.7.0", "https://developer.android.com/jetpack/androidx"),
	androidApache("androidx.core:core-ktx", "AndroidX Core KTX", "1.15.0", "https://developer.android.com/jetpack/androidx"),
	androidApache("androidx.webkit:webkit", "AndroidX WebKit", "1.12.1", "https://developer.android.com/jetpack/androidx"),
	androidApache("com.squareup.okhttp3:okhttp", "OkHttp", "4.12.0", "https://square.github.io/okhttp/"),
	stripeAndroid("stripeterminal-core", "Tap to Pay and on-reader builds"),
	stripeAndroid("stripeterminal-taptopay", "Tap to Pay builds only"),
	stripeAndroid("stripeterminal-appsondevices", "on-reader builds only"),
	{Section: sectionIOS, Declared: "stripe-terminal-ios-spm@6.0.0", Component: Component{
		Name: "Stripe Terminal iOS SDK (stripe-terminal-ios-spm)", Version: "6.0.0",
		Source:  "https://github.com/stripe/stripe-terminal-ios-spm (licence text from https://github.com/stripe/stripe-terminal-ios, the SDK's source repository; the SwiftPM mirror carries no LICENSE file)",
		Licence: "MIT, subject to the Stripe Terminal Terms", LicenceFiles: []string{stripeLicence}}},
}

var (
	gradleValRe = regexp.MustCompile(`^\s*val\s+(\w+)\s*=\s*"([^"]+)"`)
	// implementation("g:a:v") or add("<config>Implementation", "g:a:v"); the
	// config must not be a test one.
	gradleDepRe = regexp.MustCompile(`^\s*(?:(\w*)[iI]mplementation\(|add\("(\w*)[iI]mplementation",\s*)"([^"]+)"`)
)

// ParseGradleDeps returns the shipped runtime coordinates "group:artifact:
// version" declared in a Gradle Kotlin build file, sorted. Test and
// androidTest configurations, file dependencies and comments are ignored; a
// "$name" version resolves against a top-level `val name = "..."`.
func ParseGradleDeps(gradle string) ([]string, error) {
	vals := map[string]string{}
	var deps []string
	for _, line := range strings.Split(gradle, "\n") {
		if m := gradleValRe.FindStringSubmatch(line); m != nil {
			vals[m[1]] = m[2]
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		m := gradleDepRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if cfg := strings.ToLower(m[1] + m[2]); strings.HasPrefix(cfg, "test") || strings.HasPrefix(cfg, "androidtest") {
			continue
		}
		coord := m[3]
		for name, v := range vals {
			coord = strings.ReplaceAll(coord, "${"+name+"}", v)
			coord = strings.ReplaceAll(coord, "$"+name, v)
		}
		if strings.Count(coord, ":") != 2 || strings.Contains(coord, "$") {
			return nil, fmt.Errorf("%s: cannot resolve dependency %q to group:artifact:version", gradleFile, m[3])
		}
		deps = append(deps, coord)
	}
	sort.Strings(deps)
	return deps, nil
}

// ParsePackageResolved returns "identity@version" for every SwiftPM pin.
func ParsePackageResolved(resolved string) ([]string, error) {
	var doc struct {
		Pins []struct {
			Identity string `json:"identity"`
			State    struct {
				Version  string `json:"version"`
				Revision string `json:"revision"`
			} `json:"state"`
		} `json:"pins"`
	}
	if err := json.Unmarshal([]byte(resolved), &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", resolvedFile, err)
	}
	var out []string
	for _, p := range doc.Pins {
		v := p.State.Version
		if v == "" {
			v = p.State.Revision
		}
		out = append(out, p.Identity+"@"+v)
	}
	sort.Strings(out)
	return out, nil
}

// CheckMobile compares the declared dependencies with the maintained list:
// a declaration with no entry, an entry with no declaration (stale) and a
// missing licence file each fail, every offender named.
func CheckMobile(gradle, resolved string, comps []MobileComponent, read func(string) (string, error)) error {
	android, err := ParseGradleDeps(gradle)
	if err != nil {
		return err
	}
	ios, err := ParsePackageResolved(resolved)
	if err != nil {
		return err
	}
	declared := map[string]bool{}
	for _, d := range append(append([]string{}, android...), ios...) {
		declared[d] = true
	}
	listed := map[string]bool{}
	var problems []string
	for _, c := range comps {
		listed[c.Declared] = true
		if !declared[c.Declared] {
			problems = append(problems, "stale entry (no longer declared): "+c.Declared)
		}
		for _, p := range c.LicenceFiles {
			if _, err := read(p); err != nil {
				problems = append(problems, fmt.Sprintf("licence file %s for %s: %v", p, c.Declared, err))
			}
		}
	}
	for d := range declared {
		if !listed[d] {
			problems = append(problems, "declared but not listed: "+d)
		}
	}
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return fmt.Errorf("mobile dependency list in tools/gen-licenses/mobile.go is out of step with %s and %s (stale or missing):\n  %s",
		gradleFile, resolvedFile, strings.Join(problems, "\n  "))
}

// RenderMobile builds the mobile sections. Each distinct licence text is
// printed once (the Apache-2.0 text is shared by five libraries); later
// entries point back at it.
func RenderMobile(comps []MobileComponent, read func(string) (string, error)) (string, error) {
	var b strings.Builder
	printed := map[string]string{}
	section := ""
	for _, c := range comps {
		if c.Section != section {
			section = c.Section
			b.WriteString("\n" + strings.Repeat("#", 72) + "\n")
			fmt.Fprintf(&b, "%s\n", section)
		}
		b.WriteString("\n" + strings.Repeat("=", 72) + "\n")
		fmt.Fprintf(&b, "%s | %s | %s\n", c.Name, c.Version, c.Licence)
		fmt.Fprintf(&b, "Source: %s\n", c.Source)
		for _, p := range c.LicenceFiles {
			if first, ok := printed[p]; ok {
				fmt.Fprintf(&b, "Licence text: the same as printed under %s\n", first)
				continue
			}
			txt, err := read(p)
			if err != nil {
				return "", fmt.Errorf("licence file %s for %s: %w", p, c.Name, err)
			}
			printed[p] = c.Name
			fmt.Fprintf(&b, "%s\n%s [%s]\n%s\n", strings.Repeat("-", 72), c.Name, p[strings.LastIndex(p, "/")+1:], strings.Repeat("-", 72))
			b.WriteString(strings.TrimSpace(strings.ReplaceAll(txt, "\r\n", "\n")) + "\n")
		}
	}
	return b.String(), nil
}
