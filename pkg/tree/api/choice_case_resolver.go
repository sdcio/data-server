package api

import (
	treeconsts "github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/types"
)

type ChoiceResolvers map[string]*choiceResolver

// AddChoice adds / registers a new Choice to the choiceCasesResolver
func (c ChoiceResolvers) AddChoice(name string) *choiceResolver {
	r := newChoiceResolver()
	c[name] = r
	return r
}

// HasRunning reports whether running holds content in any case of any choice.
func (c ChoiceResolvers) HasRunning() bool {
	for _, r := range c {
		for _, elem := range r.elements {
			if elem.inRunning {
				return true
			}
		}
	}
	return false
}

// GetDeletes returns the names of the elements that need to be deleted.
func (c ChoiceResolvers) GetDeletes() []string {
	if c == nil {
		return nil
	}
	var result []string
	for _, cases := range c {
		result = append(result, cases.GetDeletes()...)
	}
	return result
}

func (c ChoiceResolvers) DeepCopy() ChoiceResolvers {
	if c == nil {
		return nil
	}
	result := ChoiceResolvers{}

	for k, v := range c {
		result[k] = v.deepCopy()
	}

	return result
}

// GetSkipElements returns the list of all choices elements that are not highes priority.
// The resulting slice is used to skip these elements.
func (c ChoiceResolvers) GetSkipElements() []string {
	var result []string
	for _, x := range c {
		result = append(result, x.GetSkipElements()...)
	}
	return result
}

// choiceResolver is a helper used to efficiently store the priority values of certain branches and their association to the cases is a choice.
// All with the goal of composing a list of elements that do not belong to the prioritised case, for exclusion on tree traversal time.
type choiceResolver struct {
	cases                map[string]*choicesCase
	elementToCaseMapping map[string]*choicesCase
	elements             map[string]*caseElement
}

func (c *choiceResolver) deepCopy() *choiceResolver {
	if c == nil {
		return nil
	}
	result := &choiceResolver{
		cases:                map[string]*choicesCase{},
		elementToCaseMapping: map[string]*choicesCase{},
		elements:             map[string]*caseElement{},
	}

	for k, v := range c.cases {
		result.cases[k] = v.deepCopy()
	}

	for _, cas := range result.cases {
		for _, elem := range cas.elements {
			result.elementToCaseMapping[elem.name] = cas
			result.elements[elem.name] = elem
		}
	}

	return result
}

// newChoiceResolver returns a ready to use choiceCasesResolver.
func newChoiceResolver() *choiceResolver {
	return &choiceResolver{
		cases:                map[string]*choicesCase{}, // case name -> case data
		elementToCaseMapping: map[string]*choicesCase{}, // element name -> case name
		elements:             map[string]*caseElement{}, //element name -> element data
	}
}

// AddCase adds / registers a case with its name and the element names that belong to the case
func (c *choiceResolver) AddCase(name string, elements []string) *choicesCase {
	cse := newChoicesCase(name)
	c.cases[name] = cse

	for _, e := range elements {
		cce := newCaseElement(e)
		c.elementToCaseMapping[e] = cse
		cse.elements[e] = cce
		c.elements[e] = cce
	}
	return cse
}

// SetValue sets the highest precedence values of the element's branch: without
// deleted variants, of orphan-deleted variants only, and without new variants;
// inRunning reports whether running holds content in the branch.
func (c *choiceResolver) SetValue(elemName string, highestWODel types.Precedence, highestOrphaned types.Precedence, highestWONew types.Precedence, inRunning bool) {
	elem := c.elements[elemName]
	elem.highestWODeleted = highestWODel
	elem.highestOrphaned = highestOrphaned
	elem.highestWONew = highestWONew
	elem.inRunning = inRunning
}

// GetSkipElements returns the names of all the elements that belong to
// cases that have not the best priority
func (c *choiceResolver) GetSkipElements() []string {
	if c == nil {
		return nil
	}
	result := make([]string, 0, len(c.elementToCaseMapping))

	bestCase := c.GetBestCaseNow()
	for elem, cas := range c.elementToCaseMapping {
		if cas == bestCase {
			continue
		}
		result = append(result, elem)
	}
	return result
}

// getBestCases returns the active case after the pending transaction and the
// active case before it. After the transaction, a remaining intent decides;
// otherwise an orphan-deleted case stays active over running, since its
// content is left on the device as is.
func (c *choiceResolver) getBestCases() (*choicesCase, *choicesCase) {
	if c == nil {
		return nil, nil
	}
	bestNow, bestNowValue := c.bestCaseBy((*choicesCase).getHighestPrecedenceWODeleted)
	if bestNowValue.Priority >= treeconsts.RunningValuesPrio {
		if orphaned, _ := c.bestCaseBy((*choicesCase).getHighestPrecedenceOrphaned); orphaned != nil {
			bestNow = orphaned
		}
	}
	bestBefore, _ := c.bestCaseBy((*choicesCase).getHighestPrecedenceWONew)
	return bestNow, bestBefore
}

// bestCaseBy returns the case with the highest precedence and that value, or
// nil if no case holds a value.
func (c *choiceResolver) bestCaseBy(value func(*choicesCase) types.Precedence) (*choicesCase, types.Precedence) {
	var best *choicesCase
	bestValue := types.LowestPrecedence
	for _, cas := range c.cases {
		if v := value(cas); v.Wins(bestValue) {
			bestValue = v
			best = cas
		}
	}
	return best, bestValue
}

func (c *choiceResolver) GetBestCaseNow() *choicesCase {
	best, _ := c.getBestCases()
	return best
}

func (c *choiceResolver) GetBestCaseBefore() *choicesCase {
	_, best := c.getBestCases()
	return best
}

// GetDeletes returns the elements of the case that was active before the
// pending transaction when another case or none is active after it. Only
// elements running holds are returned, since the device rejects deletes of
// absent content.
func (c *choiceResolver) GetDeletes() []string {
	var result []string
	highestCaseNow, highestCaseBefore := c.getBestCases()

	if highestCaseBefore != nil && highestCaseBefore != highestCaseNow {
		for name, elem := range highestCaseBefore.elements {
			if elem.inRunning {
				result = append(result, name)
			}
		}
	}

	return result
}

// GetElementNames retrieve all the Element names involved in the Choice
func (c *choiceResolver) GetElementNames() []string {
	result := make([]string, 0, len(c.elementToCaseMapping))
	for elemName := range c.elementToCaseMapping {
		result = append(result, elemName)
	}
	return result
}

// choicesCase is the representation of a case in the choiceCasesResolver.
type choicesCase struct {
	name     string
	elements map[string]*caseElement
}

func newChoicesCase(name string) *choicesCase {
	return &choicesCase{
		name:     name,
		elements: map[string]*caseElement{},
	}
}

func (c *choicesCase) GetElementNames() []string {
	result := make([]string, 0, len(c.elements))
	for name := range c.elements {
		result = append(result, name)
	}
	return result
}

func (c *choicesCase) getHighestPrecedenceWONew() types.Precedence {
	result := types.LowestPrecedence
	for _, elem := range c.elements {
		if elem.highestWONew.Wins(result) {
			result = elem.highestWONew
		}
	}
	return result
}

func (c *choicesCase) getHighestPrecedenceWODeleted() types.Precedence {
	result := types.LowestPrecedence
	for _, elem := range c.elements {
		if elem.highestWODeleted.Wins(result) {
			result = elem.highestWODeleted
		}
	}
	return result
}

func (c *choicesCase) getHighestPrecedenceOrphaned() types.Precedence {
	result := types.LowestPrecedence
	for _, elem := range c.elements {
		if elem.highestOrphaned.Wins(result) {
			result = elem.highestOrphaned
		}
	}
	return result
}

func (c *choicesCase) deepCopy() *choicesCase {
	if c == nil {
		return nil
	}
	result := &choicesCase{
		name:     c.name,
		elements: make(map[string]*caseElement),
	}
	for k, v := range c.elements {
		result.elements[k] = v.deepCopy()
	}
	return result
}

type caseElement struct {
	name             string
	highestWODeleted types.Precedence
	highestOrphaned  types.Precedence
	highestWONew     types.Precedence
	inRunning        bool
}

func newCaseElement(name string) *caseElement {
	return &caseElement{
		name:             name,
		highestWODeleted: types.LowestPrecedence,
		highestOrphaned:  types.LowestPrecedence,
		highestWONew:     types.LowestPrecedence,
	}
}

func (c *caseElement) deepCopy() *caseElement {
	if c == nil {
		return nil
	}
	return &caseElement{
		name:             c.name,
		highestWODeleted: c.highestWODeleted,
		highestOrphaned:  c.highestOrphaned,
		highestWONew:     c.highestWONew,
		inRunning:        c.inRunning,
	}
}
