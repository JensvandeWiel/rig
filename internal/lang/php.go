package lang

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/JensvandeWiel/rig/internal/core"
)

var (
	_ core.Runtime   = PHP{}
	_ core.Commander = PHP{}
)

const (
	_php        = "php"
	_defaultPHP = "8.4"
	_xdebug     = "xdebug"
	_frankenphp = "frankenphp"
	_gssMode    = "PGGSSENCMODE"
	// _seriesParts is how many parts name a PHP series.
	_seriesParts = 2
)

var _iniKey = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.]*$`)

// PHP is the PHP runtime.
type PHP struct {
	// GuardDir is where the guard's files go, see [PHP.Guard]. Empty writes none.
	GuardDir string
}

// Name implements [core.Runtime].
func (PHP) Name() string { return _php }

// Schema implements [core.Runtime].
func (p PHP) Schema() core.ConfigSchema {
	return core.ConfigSchema{
		Section:       _php,
		Tools:         []string{_php},
		ProtectedEnv:  []string{"PHP_INI_SCAN_DIR", "PHPRC"},
		Validate:      p.validate,
		ValidateLocal: validateLocalPHP,
	}
}

// Commands implements [core.Commander].
func (PHP) Commands() []core.Command {
	return []core.Command{{
		Name:    _xdebug,
		Short:   "Turn Xdebug on or off for this checkout",
		Choices: []string{"on", "off"},
		Local:   func(choice string) core.Section { return core.Section{_xdebug: choice == "on"} },
	}}
}

// validateLocalPHP allows what is personal and harmless in rig.local.toml.
func validateLocalPHP(section core.Section) error {
	if err := checkKeys(_php, section, _xdebug); err != nil {
		return err
	}
	if value, ok := section[_xdebug]; ok {
		if _, isBool := value.(bool); !isBool {
			return core.ConfigErrorf("php.xdebug must be true or false")
		}
	}
	return nil
}

// ManagedEnv implements [core.Runtime].
func (PHP) ManagedEnv() []string { return []string{"PHP_CLI_SERVER_WORKERS", _gssMode} }

// Env implements [core.Runtime]. More than one worker lets artisan serve answer
// the app's requests to itself.
//
// Those workers are forked, and on macOS a fork that asks Kerberos for a ticket
// crashes, which libpq does before it connects. rig's server takes none.
func (PHP) Env(cfg core.Config, _ core.Instance) []core.EnvVar {
	env := []core.EnvVar{{Name: "PHP_CLI_SERVER_WORKERS", Value: "4", Source: _php}}
	if _, ok := cfg.Services[core.ServicePostgres]; ok {
		env = append(env, core.EnvVar{Name: _gssMode, Value: "disable", Source: _php})
	}
	return env
}

// protectedINI reports whether a php.ini key belongs to rig: paths, TLS and
// anything that loads code or runs a command.
func protectedINI(key string) bool {
	protected := []string{
		"extension", "extension_dir", "zend_extension", "auto_prepend_file", "auto_append_file",
		"open_basedir", "curl.cainfo", "openssl.cafile", "openssl.capath", "sendmail_path",
		"disable_functions", "disable_classes", "ffi.enable", "ffi.preload", "opcache.preload",
		"opcache.preload_user", "include_path", "error_log", "session.save_path", "sys_temp_dir",
		"upload_tmp_dir", "mail.force_extra_parameters", "mail.log", "opcache.file_cache",
		"variables_order", "register_argc_argv",
	}
	return slices.Contains(protected, strings.ToLower(strings.TrimSpace(key)))
}

func validateINI(value any) error {
	if value == nil {
		return nil
	}
	ini, ok := value.(map[string]any)
	if !ok {
		return core.ConfigErrorf("php.ini must be a table")
	}
	for key, setting := range ini {
		// Keys and values become lines of php.ini, so neither may add one.
		if !_iniKey.MatchString(key) {
			return core.ConfigErrorf("php.ini: %q is not a setting", key)
		}
		if text, isText := setting.(string); isText && strings.ContainsFunc(text, unicode.IsControl) {
			return core.ConfigErrorf("php.ini.%s must be a single line", key)
		}
		if protectedINI(key) {
			return core.ConfigErrorf("php.ini may not set %q, it belongs to rig", key)
		}
		switch setting.(type) {
		case string, bool, int, int64, float64:
		default:
			return core.ConfigErrorf("php.ini.%s must be a single value", key)
		}
	}
	return nil
}

// Toolchain implements [core.Runtime]. The driver of the chosen database is
// always added.
func (PHP) Toolchain(cfg core.Config) ([]core.Tool, error) {
	extensions, err := stringList(_php, cfg.Sections[_php], "extensions")
	if err != nil {
		return nil, err
	}
	extensions = slices.Clone(extensions)
	if _, ok := cfg.Services[core.ServicePostgres]; ok {
		extensions = append(extensions, "pdo_pgsql", "pgsql")
	}
	if _, ok := cfg.Services[core.ServiceMySQL]; ok {
		extensions = append(extensions, "pdo_mysql", "mysqli")
	}
	tools := []core.Tool{
		{Name: _php, Version: cfg.Toolchain[_php], Extensions: extensions},
		{Name: _composer},
	}
	if cfg.Sections[_php]["server"] == _frankenphp {
		tools = append(tools, core.Tool{Name: _frankenphp})
	}
	return tools, nil
}

// Install implements [core.Installer].
func (PHP) Install(core.Config) []core.Step {
	return []core.Step{{
		Name: _composer, Args: []string{_composer, _install, "--no-interaction"},
		Needs: "composer.json", Creates: "vendor/autoload.php",
		Inputs: []string{"composer.json", "composer.lock"},
	}}
}

// Configure implements [core.Runtime].
func (PHP) Configure(_ context.Context, dir string, cfg *core.Config) error {
	var composer struct {
		Require map[string]string `json:"require"`
	}
	if _, err := readJSON(dir, "composer.json", &composer); err != nil {
		return err
	}
	cfg.Toolchain[_php] = phpSeries(composer.Require[_php])
	// Only extensions that are not part of PHP or of the default set of
	// nixpkgs need to be asked for, but asking again does no harm.
	optional := []string{
		"apcu", "bcmath", "exif", "gd", "gmp", "imagick", "imap", "intl", "ldap", "memcached",
		"mongodb", "pcntl", "redis", "soap", "sodium", "xsl", "zip",
	}
	var extensions []string
	for name := range composer.Require {
		if extension, ok := strings.CutPrefix(name, "ext-"); ok && slices.Contains(optional, extension) {
			extensions = append(extensions, extension)
		}
	}
	slices.Sort(extensions)
	section := core.Section{"server": "artisan"}
	if len(extensions) > 0 {
		section["extensions"] = extensions
	}
	cfg.Sections[_php] = section
	return nil
}

func (PHP) validate(cfg core.Config) error {
	section := cfg.Sections[_php]
	if err := checkKeys(_php, section, "server", "extensions", "ini"); err != nil {
		return err
	}
	if _, err := option(_php, section, "server", "artisan", _frankenphp); err != nil {
		return err
	}
	extensions, err := stringList(_php, section, "extensions")
	if err != nil {
		return err
	}
	for _, name := range extensions {
		if !core.ValidExtension(name) {
			return core.ConfigErrorf("php.extensions: %q is not an extension name", name)
		}
		if name == _xdebug {
			return core.ConfigErrorf("php.extensions: turn Xdebug on with `rig php xdebug on` instead")
		}
	}
	if cfg.Toolchain[_php] == "" {
		return core.ConfigErrorf("toolchain.php is missing")
	}
	return validateINI(section["ini"])
}

// phpSeries picks the series for a Composer constraint such as "^8.2": the
// default when one of its alternatives allows it, and else the lowest series
// one of them starts at.
func phpSeries(constraint string) string {
	lowest := ""
	for alternative := range strings.SplitSeq(constraint, "|") {
		from := firstVersion(alternative, _seriesParts)
		if from == "" {
			continue
		}
		alternative = strings.TrimSpace(alternative)
		// An upper bound alone: the newest series below it, at most the default.
		if strings.HasPrefix(alternative, "<") {
			from = newestBelow(alternative)
			if minorOf(from) >= minorOf(_defaultPHP) {
				return _defaultPHP
			}
		} else if allows(alternative, from, _defaultPHP) {
			return _defaultPHP
		}
		if lowest == "" || minorOf(from) < minorOf(lowest) {
			lowest = from
		}
	}
	if lowest == "" {
		return _defaultPHP
	}
	return lowest
}

// newestBelow returns the newest series that "<8.4" or "<=8.3" allows.
func newestBelow(alternative string) string {
	bound := firstVersion(alternative, _seriesParts+1)
	series := firstVersion(alternative, _seriesParts)
	// "<=8.3" includes 8.3, and "<8.3.5" some releases of it.
	if strings.HasPrefix(alternative, "<=") || !strings.HasSuffix(bound, ".0") {
		return series
	}
	major, minor, _ := strings.Cut(series, ".")
	a, _ := strconv.Atoi(major)
	b, _ := strconv.Atoi(minor)
	if b == 0 {
		// 7.4 is the last series of PHP 7.
		return strconv.Itoa(a-1) + ".4"
	}
	return major + "." + strconv.Itoa(b-1)
}

// allows reports whether an alternative that starts at from can be met by
// series. It knows the ways a project pins PHP; anything else is a lower bound.
func allows(alternative, from, series string) bool {
	if minorOf(series) < minorOf(from) {
		return false
	}
	major, _, _ := strings.Cut(from, ".")
	sameMajor := strings.HasPrefix(series, major+".")
	version := strings.TrimLeft(alternative, "^~=v ")
	switch {
	case strings.HasPrefix(alternative, ">"):
		upper := strings.Index(alternative, "<")
		return upper < 0 || minorOf(series) < minorOf(firstVersion(alternative[upper:], _seriesParts))
	case strings.HasPrefix(alternative, "^"):
		return sameMajor
	// "~8.3" goes up to 9, "~8.3.0" stays in 8.3.
	case strings.HasPrefix(alternative, "~"):
		return sameMajor && (strings.Count(version, ".") < _seriesParts || series == from)
	case strings.HasSuffix(version, ".*"):
		return strings.HasPrefix(series+".", strings.TrimSuffix(version, "*"))
	default:
		return series == from
	}
}

// minorOf turns "8.4" into a number that sorts like the version.
func minorOf(series string) int {
	const perMajor = 1000
	major, minor, _ := strings.Cut(series, ".")
	// Both were matched as digits by firstVersion.
	a, _ := strconv.Atoi(major)
	b, _ := strconv.Atoi(minor)
	return a*perMajor + b
}

// firstVersion returns the first parts of the first version written in s, or ""
// when s has none. With two parts, a missing minor version counts as zero.
func firstVersion(s string, parts int) string {
	start := strings.IndexFunc(s, func(r rune) bool { return r >= '0' && r <= '9' })
	if start < 0 {
		return ""
	}
	s = s[start:]
	if end := strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && r != '.' }); end >= 0 {
		s = s[:end]
	}
	fields := strings.Split(strings.Trim(s, "."), ".")
	for len(fields) < parts {
		fields = append(fields, "0")
	}
	return strings.Join(fields[:parts], ".")
}
