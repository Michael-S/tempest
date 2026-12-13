// Package settings provides support for working with the data in settings.capnp;
// see the comments in that file for an overview.
package settings

import (
	"math"
	"os"
	"sort"
	"strconv"

	"capnproto.org/go/capnp/v3/std/capnp/schema"
	"zenhack.net/go/tempest/capnp/settings"
	"zenhack.net/go/util"
)

var settingsInfo map[string]settings.Setting

// settingDefaults holds each setting's schema default rendered as text ("" for
// settings with no declared default). It is built from adminSettings so a
// schema change cannot silently disagree with a hand-written table.
var settingDefaults map[string]string

func init() {
	settings.AdminSettings.Message().ResetReadLimit(math.MaxUint64)
	size := settings.AdminSettings.Len()
	settingsInfo = make(map[string]settings.Setting, size)
	settingDefaults = make(map[string]string, size)
	for i := 0; i < size; i++ {
		setting := settings.AdminSettings.At(i)
		name, err := setting.Name()
		util.Chkfatal(err)
		settingsInfo[name] = setting
		def, _ := defaultString(setting)
		settingDefaults[name] = def
	}
}

// A Source can be queried for settings.
type Source interface {
	// Get the value of a setting by name, which must have type string (panics otherwise).
	GetString(name string) string

	// Get the value of a setting by name, which must have type uint16 (panics otherwise).
	GetUint16(name string) uint16

	// Get the value of a setting by name, which must have type bool (panics otherwise).
	GetBool(name string) bool

	// Get a numeric setting as an int. Accepts decimal text settings too, so
	// GetInt("HTTP_PORT") works despite the port being text in the schema.
	GetInt(name string) int

	// Names returns the names of every setting this source can serve,
	// including ones still at their schema default.
	Names() []string
}

// Environ is a Source that pulls settings from environment variables
var Environ Source = envSource{}

type envSource struct{}

func (envSource) GetString(name string) string {
	s := getSettingInfo(name, schema.Type_Which_text)
	val := getFromEnv(s)
	if val == "" && s.HasDefault() {
		def, err := s.Default()
		util.Chkfatal(err)
		val, err = def.Text()
		util.Chkfatal(err)
	}
	return val
}

func (envSource) GetUint16(name string) uint16 {
	s := getSettingInfo(name, schema.Type_Which_uint16)
	str := getFromEnv(s)
	if str == "" && s.HasDefault() {
		var err error
		val, err := s.Default()
		util.Chkfatal(err)
		return val.Uint16()
	}
	u64, err := strconv.ParseUint(str, 10, 16)
	util.Chkfatal(err)
	return uint16(u64)
}

func (envSource) GetBool(name string) bool {
	s := getSettingInfo(name, schema.Type_Which_bool)
	str := getFromEnv(s)
	if str == "" && s.HasDefault() {
		def, err := s.Default()
		util.Chkfatal(err)
		return def.Bool()
	}
	val, err := strconv.ParseBool(str)
	util.Chkfatal(err)
	return val
}

func (envSource) GetInt(name string) int {
	getSettingInfoAny(name)
	str := getFromEnv(settingsInfo[name])
	if str == "" {
		return util.Must(strconv.Atoi(settingDefaults[name]))
	}
	val, err := strconv.Atoi(str)
	util.Chkfatal(err)
	return val
}

// Names returns the settings declared in the schema: those are exactly the
// variables the environment can override.
func (envSource) Names() []string {
	ret := make([]string, 0, len(settingsInfo))
	for name := range settingsInfo {
		ret = append(ret, name)
	}
	sort.Strings(ret)
	return ret
}

// Read the environment variable specified in s.name
func getFromEnv(s settings.Setting) string {
	varName, err := s.Name()
	util.Chkfatal(err)
	return os.Getenv(varName)
}

// Get the setting struct for the named setting, panicking if it does not have the
// specified type.
func getSettingInfo(name string, expectedType schema.Type_Which) settings.Setting {
	setting, ok := settingsInfo[name]
	if !ok {
		panic("No such setting: " + name)
	}
	typ, err := setting.Type()
	util.Chkfatal(err)
	if typ.Which() != expectedType {
		panic("setting " + name + " is not of type " + expectedType.String())
	}
	return setting
}
