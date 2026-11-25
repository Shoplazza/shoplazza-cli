package app

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// ReleaseOutcome maps a release's status to the command result shared by
// deploy, release and retry: succeeded and still-running releases exit 0 (a
// running one gets a stderr pointer to `app release status`); a partial or
// full failure is an API-class error naming each failed extension.
func ReleaseOutcome(rel *Release, warn io.Writer) *output.ExitError {
	if rel == nil {
		return nil
	}
	switch rel.Status {
	case ReleasePartialFailed, ReleaseFailed:
		failed := failedItems(rel)
		msg := fmt.Sprintf("release %s of version %s %s", rel.ID, rel.Version, rel.Status)
		if reason := releaseErrorText(rel); reason != "" {
			msg += " (" + reason + ")"
		}
		if len(failed) > 0 {
			msg += ": " + strings.Join(failed, ", ")
		}
		return output.ErrWithHint(output.ExitAPI, output.TypeAPI, msg,
			fmt.Sprintf("fix the cause, then run: shoplazza app release retry %s", rel.ID)).
			WithField("release", rel)
	case ReleasePending, ReleaseRunning:
		if warn != nil {
			fmt.Fprintf(warn, "notice: release %s is still processing installed stores; check progress with: shoplazza app release status %s\n",
				rel.ID, rel.ID)
		}
	}
	return nil
}

// releaseErrorText renders the release-level failure as "code: message".
func releaseErrorText(rel *Release) string {
	switch {
	case rel.ErrorCode != "" && rel.ErrorMessage != "":
		return rel.ErrorCode + ": " + rel.ErrorMessage
	case rel.ErrorCode != "":
		return rel.ErrorCode
	}
	return rel.ErrorMessage
}

// failedItems renders each failed item as "type handle (error.code)".
func failedItems(rel *Release) []string {
	var out []string
	for _, it := range rel.Items {
		if it.Status != ReleaseFailed {
			continue
		}
		s := it.Type + " " + it.Handle
		if it.Error != nil && it.Error.Code != "" {
			s += " (" + it.Error.Code + ")"
		}
		out = append(out, s)
	}
	return out
}

// PlanExt is one extension in a release preview.
type PlanExt struct {
	Type        string
	Name        string
	FromVersion string // live version; empty when it is not live
	ToVersion   string // target version; empty when unknown (deploy builds it later)
	// Reonline marks an extension the app already has but which is not live now
	// (it was deactivated, or its version was never released).
	Reonline bool
}

// ReleasePlan is what a release changes on installed stores.
type ReleasePlan struct {
	Online  []PlanExt // in the target version: new, updated or back online
	Offline []PlanExt // live now, missing from the target version
}

// IdentityDeactivated is the identity status of an extension taken offline.
const IdentityDeactivated = "deactivated"

func planKey(typ, name string) string { return typ + "/" + name }

// PlanKey identifies an extension across versions: (type, name).
func PlanKey(e Extension) string { return planKey(e.ExtensionType, e.ExtensionName) }

// NotLive returns the target extensions missing from the live version: the
// ones a release brings online.
func NotLive(target, live []Extension) []Extension {
	liveBy := make(map[string]bool, len(live))
	for _, e := range live {
		liveBy[PlanKey(e)] = true
	}
	var out []Extension
	for _, e := range target {
		if !liveBy[PlanKey(e)] {
			out = append(out, e)
		}
	}
	return out
}

// PlanRelease diffs the target version against the live one by (type, name).
// A target extension that is not live is marked Reonline when identity (keyed
// by PlanKey) reports it deactivated. Without a status for it (older servers)
// it falls back to known, every extension the app has: known but not live
// counts as back online.
func PlanRelease(target, live, known []Extension, identity map[string]string) ReleasePlan {
	liveBy := make(map[string]Extension, len(live))
	for _, e := range live {
		liveBy[planKey(e.ExtensionType, e.ExtensionName)] = e
	}
	knownBy := make(map[string]bool, len(known))
	for _, e := range known {
		knownBy[planKey(e.ExtensionType, e.ExtensionName)] = true
	}
	var plan ReleasePlan
	inTarget := make(map[string]bool, len(target))
	for _, e := range target {
		k := planKey(e.ExtensionType, e.ExtensionName)
		inTarget[k] = true
		p := PlanExt{Type: e.ExtensionType, Name: e.ExtensionName, ToVersion: e.ExtensionVersion}
		if l, ok := liveBy[k]; ok {
			p.FromVersion = l.ExtensionVersion
		} else if st, ok := identity[k]; ok && st != "" {
			p.Reonline = st == IdentityDeactivated
		} else {
			p.Reonline = knownBy[k]
		}
		plan.Online = append(plan.Online, p)
	}
	for _, e := range live {
		if !inTarget[planKey(e.ExtensionType, e.ExtensionName)] {
			plan.Offline = append(plan.Offline, PlanExt{Type: e.ExtensionType, Name: e.ExtensionName, FromVersion: e.ExtensionVersion})
		}
	}
	sortPlan(plan.Online)
	sortPlan(plan.Offline)
	return plan
}

func sortPlan(p []PlanExt) {
	sort.Slice(p, func(i, j int) bool { return planKey(p[i].Type, p[i].Name) < planKey(p[j].Type, p[j].Name) })
}

// Render writes the preview shown before a release is confirmed.
func (p ReleasePlan) Render(w io.Writer) {
	fmt.Fprintln(w, "Will go online:")
	if len(p.Online) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, e := range p.Online {
		fmt.Fprintf(w, "  %s %s%s\n", e.Type, e.Name, onlineNote(e))
	}
	fmt.Fprintln(w, "Will go offline:")
	if len(p.Offline) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, e := range p.Offline {
		fmt.Fprintf(w, "  %s %s %s\n", e.Type, e.Name, e.FromVersion)
	}
}

func onlineNote(e PlanExt) string {
	switch {
	case e.FromVersion != "" && e.ToVersion != "":
		return " " + e.FromVersion + " -> " + e.ToVersion
	case e.FromVersion != "":
		return " (update from " + e.FromVersion + ")"
	case e.Reonline:
		return versionPrefix(e.ToVersion) + " (back online; currently offline)"
	default:
		return versionPrefix(e.ToVersion) + " (new)"
	}
}

func versionPrefix(v string) string {
	if v == "" {
		return ""
	}
	return " " + v
}

// NewFunctionExtension is the /deploy payload entry for one function version.
func NewFunctionExtension(id, name, version, versionID, inputQuery string) Extension {
	return Extension{
		ExtensionID: id, ExtensionName: name, ExtensionType: "function",
		ExtensionVersion: version, ExtensionVersionID: flexStr(versionID), InputQuery: inputQuery,
	}
}
