// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package expr

import (
	"math"
	"strconv"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/cost"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
)

// Overload IDs of the functions this package adds to CEL.
const (
	overloadMerge   = "servicegraph_merge_map_map"
	overloadWith    = "servicegraph_with_dyn_string_dyn"
	overloadWithout = "servicegraph_without_map_list"
	overloadGroupBy = "servicegraph_group_by_list_string"
	overloadSum     = "servicegraph_sum_list"
	overloadAvg     = "servicegraph_avg_list"
	overloadZip     = "servicegraph_zip_list_list"
)

// functions declares what this package adds to CEL. The standard language
// builds new maps and lists but cannot change one: these functions return
// modified copies and never touch their arguments.
//
//	merge(a, b)             a with the entries of b added; b wins
//	with(obj, path, value)  obj with the value at the dotted path replaced
//	without(obj, keys)      obj without the listed keys
//	group_by(list, path)    map from the value at path to the elements having it
//	sum(list), avg(list)    of a list of numbers
//	zip(a, b)               list of [a[i], b[i]] pairs
func functions() []cel.EnvOption {
	dynMap := cel.MapType(cel.DynType, cel.DynType)
	dynList := cel.ListType(cel.DynType)
	return []cel.EnvOption{
		cel.Function("merge", cel.Overload(overloadMerge,
			[]*cel.Type{dynMap, dynMap}, dynMap, cel.BinaryBinding(mergeMaps))),
		cel.Function("with", cel.Overload(overloadWith,
			[]*cel.Type{cel.DynType, cel.StringType, cel.DynType}, cel.DynType, cel.FunctionBinding(withPath))),
		cel.Function("without", cel.Overload(overloadWithout,
			[]*cel.Type{dynMap, cel.ListType(cel.StringType)}, dynMap, cel.BinaryBinding(withoutKeys))),
		cel.Function("group_by", cel.Overload(overloadGroupBy,
			[]*cel.Type{dynList, cel.StringType}, cel.MapType(cel.DynType, dynList), cel.BinaryBinding(groupBy))),
		cel.Function("sum", cel.Overload(overloadSum,
			[]*cel.Type{dynList}, cel.DynType, cel.UnaryBinding(sum))),
		cel.Function("avg", cel.Overload(overloadAvg,
			[]*cel.Type{dynList}, cel.DoubleType, cel.UnaryBinding(avg))),
		cel.Function("zip", cel.Overload(overloadZip,
			[]*cel.Type{dynList, dynList}, cel.ListType(dynList), cel.BinaryBinding(zip))),
	}
}

// functionCosts tells the cost tracker what a call of each function costs, so
// that the cost limit also bounds them. A call costs about one unit per
// element it copies or visits: for "with", the elements of every container
// along the path, each of which is copied.
func functionCosts() []cel.ProgramOption {
	sizes := func(indexes ...int) cost.FunctionTracker {
		return func(args []ref.Val, _ ref.Val) *uint64 {
			total := uint64(1)
			for _, i := range indexes {
				if i < len(args) {
					total += size(args[i])
				}
			}
			return &total
		}
	}
	return []cel.ProgramOption{cel.CostTrackerOptions(
		cost.OverloadTracker(overloadMerge, sizes(0, 1)),
		cost.OverloadTracker(overloadWith, withCost),
		cost.OverloadTracker(overloadWithout, sizes(0, 1)),
		cost.OverloadTracker(overloadGroupBy, sizes(0)),
		cost.OverloadTracker(overloadSum, sizes(0)),
		cost.OverloadTracker(overloadAvg, sizes(0)),
		cost.OverloadTracker(overloadZip, sizes(0, 1)),
		// The encoders extension of cel-go declares the JSON and YAML
		// functions with an unbounded cost, so under any cost limit they
		// always fail. They are charged here like the standard string
		// functions: one unit per ten bytes of text read or written.
		cost.OverloadTracker("json_parse_string", textCost(0)),
		cost.OverloadTracker("json_parse_string_type", textCost(0)),
		cost.OverloadTracker("yaml_parse_string", textCost(0)),
		cost.OverloadTracker("yaml_parse_string_type", textCost(0)),
		cost.OverloadTracker("json_encode_dyn", textCost(-1)),
		cost.OverloadTracker("yaml_encode_dyn", textCost(-1)),
	)}
}

// textCost is the cost of a function that reads or writes text: one unit,
// and one per ten bytes of the string argument at index, or of the result
// when index is -1.
func textCost(index int) cost.FunctionTracker {
	return func(args []ref.Val, result ref.Val) *uint64 {
		value := result
		if index >= 0 && index < len(args) {
			value = args[index]
		}
		total := uint64(1)
		if text, ok := value.(types.String); ok {
			total += uint64(len(text)) / 10
		}
		return &total
	}
}

// withCost is the cost of with(obj, path, value): one unit, and one per
// element of each container along the path, as setPath copies them all.
func withCost(args []ref.Val, _ ref.Val) *uint64 {
	total := uint64(1)
	if len(args) < 2 {
		return &total
	}
	path, ok := args[1].(types.String)
	if !ok {
		total += size(args[0])
		return &total
	}
	segments, problem := splitPath(string(path))
	if problem != "" {
		total += size(args[0])
		return &total
	}
	target := args[0]
	for _, segment := range segments {
		total += size(target)
		child, found := getPath(target, []string{segment})
		if !found {
			break
		}
		target = child
	}
	return &total
}

// size returns the number of elements of a list or map, and 0 for any other
// value.
func size(value ref.Val) uint64 {
	if sizer, ok := value.(traits.Sizer); ok {
		if n, ok := sizer.Size().(types.Int); ok && n > 0 {
			return uint64(n)
		}
	}
	return 0
}

// entries copies the entries of a map.
func entries(m traits.Mapper, extra int) map[ref.Val]ref.Val {
	out := make(map[ref.Val]ref.Val, int(size(m))+extra)
	it := m.Iterator()
	for it.HasNext() == types.True {
		key := it.Next()
		out[key] = m.Get(key)
	}
	return out
}

// elements copies the elements of a list.
func elements(l traits.Lister) []ref.Val {
	out := make([]ref.Val, 0, int(size(l)))
	it := l.Iterator()
	for it.HasNext() == types.True {
		out = append(out, it.Next())
	}
	return out
}

func newMap(entries map[ref.Val]ref.Val) ref.Val {
	return types.NewRefValMap(types.DefaultTypeAdapter, entries)
}

func newList(elements []ref.Val) ref.Val {
	return types.NewRefValList(types.DefaultTypeAdapter, elements)
}

// mergeMaps implements merge(a, b).
func mergeMaps(a, b ref.Val) ref.Val {
	first, ok := a.(traits.Mapper)
	if !ok {
		return types.NewErr("merge: the first argument must be a map, got %s", a.Type().TypeName())
	}
	second, ok := b.(traits.Mapper)
	if !ok {
		return types.NewErr("merge: the second argument must be a map, got %s", b.Type().TypeName())
	}
	out := entries(first, int(size(second)))
	it := second.Iterator()
	for it.HasNext() == types.True {
		key := it.Next()
		out[key] = second.Get(key)
	}
	return newMap(out)
}

// withPath implements with(obj, path, value).
func withPath(args ...ref.Val) ref.Val {
	if len(args) != 3 {
		return types.NewErr("with: expected 3 arguments, got %d", len(args))
	}
	path, ok := args[1].(types.String)
	if !ok {
		return types.NewErr("with: the path must be a string, got %s", args[1].Type().TypeName())
	}
	segments, problem := splitPath(string(path))
	if problem != "" {
		return types.NewErr("with: %s", problem)
	}
	return setPath(args[0], segments, args[2], string(path))
}

// splitPath splits a dotted path ("detections.0.label") into its segments.
func splitPath(path string) ([]string, string) {
	if path == "" {
		return nil, "the path is empty"
	}
	segments := strings.Split(path, ".")
	for _, segment := range segments {
		if segment == "" {
			return nil, "the path " + strconv.Quote(path) + " has an empty segment"
		}
	}
	return segments, ""
}

// setPath returns a copy of target in which the value at segments is value.
// Only the containers along the path are copied. A missing map key is
// created, with maps for the missing levels below it; a list is never
// extended.
func setPath(target ref.Val, segments []string, value ref.Val, path string) ref.Val {
	if len(segments) == 0 {
		return value
	}
	segment, rest := segments[0], segments[1:]
	switch container := target.(type) {
	case types.Null:
		// A missing level: create it.
		return setPath(newMap(map[ref.Val]ref.Val{}), segments, value, path)
	case traits.Mapper:
		key := types.String(segment)
		child, found := container.Find(key)
		if !found {
			child = types.NullValue
		}
		updated := setPath(child, rest, value, path)
		if types.IsError(updated) {
			return updated
		}
		out := entries(container, 1)
		out[key] = updated
		return newMap(out)
	case traits.Lister:
		index, err := strconv.Atoi(segment)
		if err != nil {
			return types.NewErr("with: %q in the path %q must be the index of a list element", segment, path)
		}
		list := elements(container)
		if index < 0 || index >= len(list) {
			return types.NewErr("with: index %d in the path %q is outside the list (%d elements)", index, path, len(list))
		}
		updated := setPath(list[index], rest, value, path)
		if types.IsError(updated) {
			return updated
		}
		list[index] = updated
		return newList(list)
	}
	return types.NewErr("with: %q in the path %q is inside a value of type %s, which has no fields", segment, path, target.Type().TypeName())
}

// getPath returns the value at segments in target.
func getPath(target ref.Val, segments []string) (ref.Val, bool) {
	for _, segment := range segments {
		switch container := target.(type) {
		case traits.Mapper:
			child, found := container.Find(types.String(segment))
			if !found {
				return nil, false
			}
			target = child
		case traits.Lister:
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 || uint64(index) >= size(container) {
				return nil, false
			}
			target = container.Get(types.Int(index))
		default:
			return nil, false
		}
	}
	return target, true
}

// withoutKeys implements without(obj, keys).
func withoutKeys(obj, keys ref.Val) ref.Val {
	container, ok := obj.(traits.Mapper)
	if !ok {
		return types.NewErr("without: the first argument must be a map, got %s", obj.Type().TypeName())
	}
	list, ok := keys.(traits.Lister)
	if !ok {
		return types.NewErr("without: the second argument must be a list of keys, got %s", keys.Type().TypeName())
	}
	out := entries(container, 0)
	it := list.Iterator()
	for it.HasNext() == types.True {
		delete(out, it.Next())
	}
	return newMap(out)
}

// groupBy implements group_by(list, path).
func groupBy(list, path ref.Val) ref.Val {
	lister, ok := list.(traits.Lister)
	if !ok {
		return types.NewErr("group_by: the first argument must be a list, got %s", list.Type().TypeName())
	}
	text, ok := path.(types.String)
	if !ok {
		return types.NewErr("group_by: the path must be a string, got %s", path.Type().TypeName())
	}
	segments, problem := splitPath(string(text))
	if problem != "" {
		return types.NewErr("group_by: %s", problem)
	}
	groups := map[ref.Val][]ref.Val{}
	it := lister.Iterator()
	for i := 0; it.HasNext() == types.True; i++ {
		element := it.Next()
		value, found := getPath(element, segments)
		if !found {
			return types.NewErr("group_by: element %d has no %q", i, string(text))
		}
		key, ok := groupKey(value)
		if !ok {
			return types.NewErr("group_by: %q of element %d is of type %s, which cannot be a map key", string(text), i, value.Type().TypeName())
		}
		groups[key] = append(groups[key], element)
	}
	out := make(map[ref.Val]ref.Val, len(groups))
	for key, members := range groups {
		out[key] = newList(members)
	}
	return newMap(out)
}

// groupKey returns value as a map key. CEL maps are keyed by strings,
// integers and booleans; JSON numbers are doubles, so a whole double is used
// as the integer it represents.
func groupKey(value ref.Val) (ref.Val, bool) {
	switch v := value.(type) {
	case types.String, types.Int, types.Uint, types.Bool:
		return value, true
	case types.Double:
		f := float64(v)
		if f == math.Trunc(f) && math.Abs(f) < 1<<53 {
			return types.Int(int64(f)), true
		}
	}
	return nil, false
}

// total adds up a list of numbers: the sum as a double, whether every element
// was an integer, and the number of elements.
func total(name string, list ref.Val) (sum float64, integers bool, count int, failure ref.Val) {
	lister, ok := list.(traits.Lister)
	if !ok {
		return 0, false, 0, types.NewErr("%s: the argument must be a list, got %s", name, list.Type().TypeName())
	}
	integers = true
	it := lister.Iterator()
	for ; it.HasNext() == types.True; count++ {
		switch v := it.Next().(type) {
		case types.Int:
			sum += float64(v)
		case types.Uint:
			sum += float64(v)
		case types.Double:
			sum += float64(v)
			integers = false
		default:
			return 0, false, 0, types.NewErr("%s: element %d is not a number", name, count)
		}
	}
	return sum, integers, count, nil
}

// sum implements sum(list): an integer when every element is an integer, a
// double otherwise. Integers are added exactly, as int64; a total that does
// not fit is an error, as it is for the + of CEL. The sum of an empty list is
// 0.
func sum(list ref.Val) ref.Val {
	result, integers, _, failure := total("sum", list)
	if failure != nil {
		return failure
	}
	if !integers {
		return types.Double(result)
	}
	var exact int64
	it := list.(traits.Lister).Iterator()
	for i := 0; it.HasNext() == types.True; i++ {
		var v int64
		switch n := it.Next().(type) {
		case types.Int:
			v = int64(n)
		case types.Uint:
			if uint64(n) > math.MaxInt64 {
				return types.NewErr("sum: element %d is too large for an integer sum", i)
			}
			v = int64(n)
		}
		if (v > 0 && exact > math.MaxInt64-v) || (v < 0 && exact < math.MinInt64-v) {
			return types.NewErr("sum: the integer total overflows")
		}
		exact += v
	}
	return types.Int(exact)
}

// avg implements avg(list). The average of an empty list is an error.
func avg(list ref.Val) ref.Val {
	result, _, count, failure := total("avg", list)
	if failure != nil {
		return failure
	}
	if count == 0 {
		return types.NewErr("avg: the list is empty")
	}
	return types.Double(result / float64(count))
}

// zip implements zip(a, b). The lists must have the same length: a silent
// truncation would hide results that do not line up.
func zip(a, b ref.Val) ref.Val {
	first, ok := a.(traits.Lister)
	if !ok {
		return types.NewErr("zip: the first argument must be a list, got %s", a.Type().TypeName())
	}
	second, ok := b.(traits.Lister)
	if !ok {
		return types.NewErr("zip: the second argument must be a list, got %s", b.Type().TypeName())
	}
	left, right := elements(first), elements(second)
	if len(left) != len(right) {
		return types.NewErr("zip: the lists have different lengths (%d and %d)", len(left), len(right))
	}
	pairs := make([]ref.Val, len(left))
	for i := range left {
		pairs[i] = newList([]ref.Val{left[i], right[i]})
	}
	return newList(pairs)
}
