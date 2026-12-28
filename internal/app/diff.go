package app

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// LocalExt is a local extension discovered under extensions/<Dir>.
type LocalExt struct {
	Dir         string
	Name        string
	Type        string
	Version     string // optional; from the extension toml. Diff ignores it.
	ExtensionID string // optional; set once known
	AppID       string // v1 extension.config.json `appId`; empty for v2. Diff ignores it.
	// MetafieldsQuery carries a function extension's declared metafield reads
	// through to UpsertFunction. Diff ignores it.
	MetafieldsQuery []MetafieldsQueryItem
	// Role is RoleShouldRedirect only on the copy of a checkout_post_purchase
	// extension built for its server entry; empty otherwise.
	Role string
}

// Pair maps a local extension to its remote counterpart. Remote is nil when the
// local extension is new (to be created).
type Pair struct {
	Local  LocalExt
	Remote *Extension
	// Replaces is the registered function of the same (name, type) that an adopted function takes out of the app.
	Replaces *Extension
}

// Diff matches local extensions to remote extension_versions deterministically
// (no interactive disambiguation). Rules applied in order:
//  1. exact extension_id
//  2. exact (name, type)
//  3. single unmatched local of a type + single unmatched remote of that type → match
//  4. any type with unmatched local(s) AND remaining unmatched remote(s) → validation error
//
// A local whose type has zero unmatched remotes is NEW (Remote == nil).
func Diff(locals []LocalExt, remotes []Extension) ([]Pair, *output.ExitError) {
	return diff(locals, remotes, make([]bool, len(locals)))
}

// diff is Diff where a local flagged nameOnly skips rules 3 and 4: unmatched
// by id or (name, type), it is NEW.
func diff(locals []LocalExt, remotes []Extension, nameOnly []bool) ([]Pair, *output.ExitError) {
	pairs := make([]Pair, len(locals))
	matched := make([]bool, len(locals))
	usedRemote := make([]bool, len(remotes))
	for i := range locals {
		pairs[i] = Pair{Local: locals[i]}
	}

	// Pass 1: exact extension_id.
	for i, l := range locals {
		if l.ExtensionID == "" {
			continue
		}
		for j := range remotes {
			if !usedRemote[j] && remotes[j].ExtensionID == l.ExtensionID {
				pairs[i].Remote = &remotes[j]
				matched[i], usedRemote[j] = true, true
				break
			}
		}
	}

	// Pass 2: exact (name, type).
	for i, l := range locals {
		if matched[i] {
			continue
		}
		for j := range remotes {
			if !usedRemote[j] && remotes[j].ExtensionType == l.Type && remotes[j].ExtensionName == l.Name {
				pairs[i].Remote = &remotes[j]
				matched[i], usedRemote[j] = true, true
				break
			}
		}
	}

	// Pass 3: single unmatched local of a type + single unmatched remote of that type.
	localsByType := map[string][]int{}
	for i := range locals {
		if !matched[i] && !nameOnly[i] {
			localsByType[locals[i].Type] = append(localsByType[locals[i].Type], i)
		}
	}
	remotesByType := map[string][]int{}
	for j := range remotes {
		if !usedRemote[j] {
			remotesByType[remotes[j].ExtensionType] = append(remotesByType[remotes[j].ExtensionType], j)
		}
	}
	for typ, li := range localsByType {
		rj := remotesByType[typ]
		if len(li) == 1 && len(rj) == 1 {
			pairs[li[0]].Remote = &remotes[rj[0]]
			matched[li[0]], usedRemote[rj[0]] = true, true
		}
	}

	// Pass 4: any type with unmatched local(s) AND remaining unmatched remote(s)
	// is ambiguous. A type with 0 remaining remotes => locals are NEW (Remote nil).
	remainLocals := map[string][]string{}
	for i := range locals {
		if !matched[i] && !nameOnly[i] {
			remainLocals[locals[i].Type] = append(remainLocals[locals[i].Type], locals[i].Name)
		}
	}
	remainRemotes := map[string]int{}
	for j := range remotes {
		if !usedRemote[j] {
			remainRemotes[remotes[j].ExtensionType]++
		}
	}
	var ambig []string
	for typ, names := range remainLocals {
		if remainRemotes[typ] > 0 {
			sort.Strings(names)
			ambig = append(ambig, fmt.Sprintf("%s: local[%s] vs %d unmatched remote(s)", typ, strings.Join(names, ","), remainRemotes[typ]))
		}
	}
	if len(ambig) > 0 {
		sort.Strings(ambig)
		return nil, output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"ambiguous extension match — "+strings.Join(ambig, "; "),
			"rename local extensions to match the remote (name,type), or set extension_id to map explicitly")
	}
	return pairs, nil
}

// localIDs lists the ids set in the local configs of the types accepted by match.
func localIDs(locals []LocalExt, match func(extType string) bool) []string {
	var ids []string
	for _, l := range locals {
		if match(l.Type) && l.ExtensionID != "" {
			ids = append(ids, l.ExtensionID)
		}
	}
	return ids
}

// matchLocals keeps an unregistered function id that has a generated version,
// holding back the registered function of the same name, and Diffs the rest;
// one that got no version pairs only by name.
//
// A checkout id with a generated version belongs to this app even when it is
// not registered (it has only been previewed): it pairs by name, else keeps
// its id. Without one it is another app's id and must not be sent.
func matchLocals(locals []LocalExt, remotes []Extension, newVers map[string]string) ([]Pair, *output.ExitError) {
	registered := make(map[string]bool, len(remotes))
	for _, r := range remotes {
		registered[r.ExtensionID] = true
	}
	adopted := make([]bool, len(locals))
	adoptedByName := map[[2]string]int{}
	restIDs := map[string]bool{}
	rest := make([]LocalExt, 0, len(locals))
	var nameOnly []bool
	for i, l := range locals {
		unregistered := l.Type == "function" && l.ExtensionID != "" && !registered[l.ExtensionID]
		if unregistered && newVers[l.ExtensionID] != "" {
			adopted[i] = true
			adoptedByName[[2]string{l.Type, l.Name}] = i
			continue
		}
		previewed := false
		if isCheckoutType(l.Type) && l.ExtensionID != "" && !registered[l.ExtensionID] {
			previewed = newVers[l.ExtensionID] != ""
			if !previewed {
				l.ExtensionID = ""
			}
		}
		rest = append(rest, l)
		nameOnly = append(nameOnly, unregistered || previewed)
		restIDs[l.ExtensionID] = true
	}
	replaces := make([]*Extension, len(locals))
	free := make([]Extension, 0, len(remotes))
	for j := range remotes {
		r := &remotes[j]
		if i, ok := adoptedByName[[2]string{r.ExtensionType, r.ExtensionName}]; ok && replaces[i] == nil && !restIDs[r.ExtensionID] {
			replaces[i] = r
			continue
		}
		free = append(free, *r)
	}
	diffed, ex := diff(rest, free, nameOnly)
	if ex != nil {
		return nil, ex
	}
	pairs := make([]Pair, 0, len(locals))
	k := 0
	for i, l := range locals {
		if adopted[i] {
			pairs = append(pairs, Pair{Local: l, Replaces: replaces[i]})
			continue
		}
		pairs = append(pairs, diffed[k])
		k++
	}
	return pairs, nil
}
