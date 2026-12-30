package toolrule

import (
	"slices"
	"strings"
)

// realNames are the names that PowerShell on Windows doesn't normally find as a
// batch file: what is in PowerShell itself, which comes before any file, and the
// programs of Windows and of Git for Windows, which are an .exe. A program that is
// missing here costs a gap, and one that is wrong here hides a command. So no program
// is here that a package or version manager for developers installs, as some of them
// do that with batch files.
var realNames = set(`
	if else elseif switch while for foreach do until try catch finally function filter param begin process end trap exit return throw break continue in

	add-content add-member add-type clear-content clear-host clear-item clear-variable compare-object compress-archive convert-path convertfrom-csv convertfrom-json convertfrom-stringdata
	convertto-csv convertto-html convertto-json convertto-xml copy-item copy-itemproperty expand-archive export-clixml export-csv foreach-object format-custom format-hex format-list format-table format-wide
	get-acl get-alias get-childitem get-ciminstance get-clipboard get-command get-content get-culture get-date get-event get-filehash get-help get-history get-host get-item get-itemproperty get-itempropertyvalue
	get-job get-location get-member get-module get-process get-psdrive get-random get-service get-timezone get-unique get-variable group-object import-clixml import-csv import-module invoke-command
	invoke-expression invoke-item invoke-restmethod invoke-webrequest join-path measure-command measure-object move-item new-alias new-guid new-item new-itemproperty new-object new-psdrive new-temporaryfile
	new-timespan new-variable out-default out-file out-host out-null out-string pop-location push-location read-host receive-job remove-item remove-itemproperty remove-job remove-module remove-variable
	rename-item resolve-path restart-service select-object select-string select-xml set-acl set-alias set-clipboard set-content set-date set-item set-itemproperty set-location set-psdebug set-strictmode
	set-variable sort-object split-path start-job start-process start-service start-sleep stop-job stop-process stop-service tee-object test-connection test-path trace-command unblock-file wait-event
	wait-job wait-process where-object write-debug write-error write-host write-information write-output write-progress write-verbose write-warning

	% ? ac cat cd chdir clc clear cli clp cls clv compare copy cp cpi cpp cvpa del diff dir echo epal epcsv erase fc fhx fl ft fw gal gc gci gcm gcs gdr ghy gi gin gjb gl gm gmo gp gps gpv group gsv gu gv h help
	history icm iex ihy ii ipal ipcsv ipmo irm iwr kill ls man md measure mi mkdir mount move mp mv nal ndr ni nmo nv ogv oh popd ps pushd pwd r rcjb rd rdr ren ri rjb rm rmdir rmo rni rnp rp rv rvpa sajb sal
	saps sasv sbp select set si sl sleep sls sort sp spjb spps spsv start sv tee type where wjb write

	attrib bash certutil cmd curl find findstr hostname icacls ipconfig netstat ping powershell reg robocopy sc schtasks scp ssh ssh-keygen systeminfo tar taskkill tasklist timeout whoami wsl xcopy

	git awk base64 basename comm cut date dirname env expr fold gawk grep head nl paste printf readlink realpath sed seq sh sha256sum stat tac tail tr uniq wc xargs
`)

func set(names string) map[string]bool {
	out := map[string]bool{}
	for _, name := range strings.Fields(names) {
		out[name] = true
	}
	return out
}

// batch reports whether the command can be a batch file with an argument that
// cmd.exe, which runs it, can read as commands. more is as in run.
//
// PowerShell also finds a batch file without its extension, in a directory too.
func (l *line) batch(words []word, more bool) bool {
	if l.os != "windows" {
		return false
	}
	name := strings.ToLower(words[0].text)
	extension := func(ends ...string) bool {
		return slices.ContainsFunc(ends, func(end string) bool { return strings.HasSuffix(name, end) })
	}
	switch {
	case extension(".cmd", ".bat"):
	case !l.powershell || realNames[name] || extension(".exe", ".com", ".ps1"):
		return false
	}
	return more || slices.ContainsFunc(words[1:], func(w word) bool { return w.expands || strings.ContainsAny(w.text, "&|<>^%\"\r\n") })
}
