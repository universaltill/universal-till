package main

import (
	"errors"
	"strings"
	"testing"
)

// ut-docs#6402: the Android and iPhone/iPad shell dependencies are listed on
// the licences page, and -check fails when the declared dependencies and the
// maintained list drift apart.

var errNoFile = errors.New("no such file")

const fixtureGradle = `
val stripeTerminalVersion = "6.0.0"
dependencies {
    implementation(files("libs/unitill-mobile.aar"))
    implementation("androidx.appcompat:appcompat:1.7.0")
    implementation("androidx.webkit:webkit:1.12.1")
    implementation("androidx.activity:activity-ktx:1.9.3")
    implementation("androidx.core:core-ktx:1.15.0")
    // a comment mentioning implementation("com.example:commented:9.9.9")
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    testImplementation("junit:junit:4.13.2")
    testImplementation("com.squareup.okhttp3:okhttp-tls:4.12.0")
    if (tapToPay) {
        add("arm64Implementation", "com.stripe:stripeterminal-taptopay:$stripeTerminalVersion")
        add("arm64Implementation", "com.stripe:stripeterminal-core:$stripeTerminalVersion")
    }
    androidTestImplementation("androidx.test:core:1.6.1")
}
`

const fixtureResolved = `{
  "pins" : [
    {
      "identity" : "stripe-terminal-ios-spm",
      "state" : { "revision" : "638c96fbc080ded9c79c52ab773d379697756fc7", "version" : "6.0.0" }
    }
  ],
  "version" : 3
}`

func TestParseGradleDeps_ShippedOnly(t *testing.T) {
	got, err := ParseGradleDeps(fixtureGradle)
	if err != nil {
		t.Fatal(err)
	}
	want := "androidx.activity:activity-ktx:1.9.3 androidx.appcompat:appcompat:1.7.0 androidx.core:core-ktx:1.15.0 androidx.webkit:webkit:1.12.1 com.squareup.okhttp3:okhttp:4.12.0 com.stripe:stripeterminal-core:6.0.0 com.stripe:stripeterminal-taptopay:6.0.0"
	if len(got) != 7 || strings.Join(got, " ") != want {
		t.Fatalf("got %d %v, want 7: %s", len(got), got, want)
	}
}

func TestParsePackageResolved_Pins(t *testing.T) {
	got, err := ParsePackageResolved(fixtureResolved)
	if err != nil || len(got) != 1 || got[0] != "stripe-terminal-ios-spm@6.0.0" {
		t.Fatalf("got %v, %v, want [stripe-terminal-ios-spm@6.0.0]", got, err)
	}
}

func fakeMobileComponents() []MobileComponent {
	mk := func(section, declared string) MobileComponent {
		return MobileComponent{Section: section, Declared: declared,
			Component: Component{Name: declared, Version: "x", Licence: "L", LicenceFiles: []string{"lic"}}}
	}
	return []MobileComponent{
		mk(sectionAndroid, "androidx.activity:activity-ktx:1.9.3"),
		mk(sectionAndroid, "androidx.appcompat:appcompat:1.7.0"),
		mk(sectionAndroid, "androidx.core:core-ktx:1.15.0"),
		mk(sectionAndroid, "androidx.webkit:webkit:1.12.1"),
		mk(sectionAndroid, "com.squareup.okhttp3:okhttp:4.12.0"),
		mk(sectionAndroid, "com.stripe:stripeterminal-core:6.0.0"),
		mk(sectionAndroid, "com.stripe:stripeterminal-taptopay:6.0.0"),
		mk(sectionIOS, "stripe-terminal-ios-spm@6.0.0"),
	}
}

func okRead(string) (string, error) { return "text", nil }

func TestCheckMobile_InStepPasses(t *testing.T) {
	if err := CheckMobile(fixtureGradle, fixtureResolved, fakeMobileComponents(), okRead); err != nil {
		t.Fatalf("in-step fixtures failed: %v", err)
	}
}

func TestCheckMobile_NewDeclaredDependencyNamed(t *testing.T) {
	g := strings.Replace(fixtureGradle, `implementation("com.squareup.okhttp3:okhttp:4.12.0")`,
		`implementation("com.squareup.okhttp3:okhttp:4.12.0")
    implementation("com.example:newlib:1.0.0")`, 1)
	err := CheckMobile(g, fixtureResolved, fakeMobileComponents(), okRead)
	if err == nil || !strings.Contains(err.Error(), "com.example:newlib:1.0.0") {
		t.Fatalf("got %v, want an error naming com.example:newlib:1.0.0", err)
	}
}

func TestCheckMobile_VersionBumpIsStale(t *testing.T) {
	g := strings.Replace(fixtureGradle, "okhttp:4.12.0", "okhttp:4.13.0", 1)
	err := CheckMobile(g, fixtureResolved, fakeMobileComponents(), okRead)
	if err == nil || !strings.Contains(err.Error(), "stale") || !strings.Contains(err.Error(), "com.squareup.okhttp3:okhttp:4.12.0") ||
		!strings.Contains(err.Error(), "com.squareup.okhttp3:okhttp:4.13.0") {
		t.Fatalf("got %v, want stale 4.12.0 and missing 4.13.0", err)
	}
}

func TestCheckMobile_SecondIOSPinNamed(t *testing.T) {
	r := strings.Replace(fixtureResolved, `"pins" : [`, `"pins" : [
    { "identity" : "other-pkg", "state" : { "version" : "1.2.3" } },`, 1)
	err := CheckMobile(fixtureGradle, r, fakeMobileComponents(), okRead)
	if err == nil || !strings.Contains(err.Error(), "other-pkg@1.2.3") {
		t.Fatalf("got %v, want an error naming other-pkg@1.2.3", err)
	}
}

func TestCheckMobile_MissingLicenceFile(t *testing.T) {
	bad := func(p string) (string, error) { return "", errNoFile }
	err := CheckMobile(fixtureGradle, fixtureResolved, fakeMobileComponents(), bad)
	if err == nil || !strings.Contains(err.Error(), "licence file lic") {
		t.Fatalf("got %v, want a missing licence file error", err)
	}
}

func TestRenderMobile_SectionsAndDirectDependenciesWording(t *testing.T) {
	out, err := RenderMobile(fakeMobileComponents(), okRead)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Android app: direct dependencies", "iPhone and iPad app", "stripe-terminal-ios-spm"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered section missing %q", want)
		}
	}
	if strings.Contains(out, "and their dependencies under the same licences") {
		t.Error("page claims transitive coverage it cannot prove")
	}
}

// Tester T2: a coordinate that cannot be resolved to group:artifact:version
// fails loudly instead of being listed half-parsed.
func TestParseGradleDeps_UnresolvableDependencyFails(t *testing.T) {
	for name, gradle := range map[string]string{
		"unknown variable": `implementation("com.example:lib:$missingVersion")`,
		"two-part":         `implementation("com.example:lib")`,
	} {
		_, err := ParseGradleDeps(gradle)
		if err == nil || !strings.Contains(err.Error(), "cannot resolve dependency") {
			t.Errorf("%s: err = %v, want 'cannot resolve dependency'", name, err)
		}
	}
}
