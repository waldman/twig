package pathparse

import (
	"strings"
	"testing"
)

func TestParse_rootNotComparable(t *testing.T) {
	_, err := Parse("relative/root", "/abs/infra/aws/p/r/e/c/x.yaml")
	if err == nil || !strings.Contains(err.Error(), "cannot make /abs/infra/aws/p/r/e/c/x.yaml relative to relative/root") {
		t.Errorf("got: %v", err)
	}
}

func TestSubstitutePathVars(t *testing.T) {
	seg := &Segments{Cloud: "aws", Profile: "prod", Region: "us-east-1", Environment: "live", Class: "services", Component: "api"}
	got := SubstitutePathVars("${cloud}/${profile}/${region}/${environment}/${class}/${component} ${module} ${other}", seg)
	want := "aws/prod/us-east-1/live/services/api ${module} ${other}"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
