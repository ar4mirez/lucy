package spec

import "regexp"

// ClassPattern is a task class (D17): the pattern shadow tasks and bench cases use, and the one
// the Flight schema states for spec.class.
const ClassPattern = `^[a-z0-9][a-z0-9-]{0,31}$`

// ClassRule says what a valid task class is, for a refusal.
const ClassRule = "a class is a lower-case letter or digit, then up to 31 lower-case letters, digits or '-' (" + ClassPattern + ")"

var classRE = regexp.MustCompile(ClassPattern)

// ValidClass reports whether s is a task class. The empty string is not one.
func ValidClass(s string) bool { return classRE.MatchString(s) }
