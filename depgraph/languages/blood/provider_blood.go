package blood

import (
	"github.com/LegacyCodeHQ/clarity/depgraph/moduleapi"
	"github.com/LegacyCodeHQ/clarity/vcs"
)

type Provider struct{}

func (Provider) Name() string { return "Blood" }

func (Provider) Extensions() []string { return []string{extension} }

func (Provider) Maturity() moduleapi.MaturityLevel { return moduleapi.MaturityBasicTests }

func (Provider) NewResolver(ctx *moduleapi.Context, reader vcs.ContentReader) moduleapi.Resolver {
	return &resolver{paths: ctx.FilesByExtension[extension], reader: reader}
}

func (Provider) IsTestFile(path string, reader vcs.ContentReader) bool {
	return isTestFile(path, reader)
}
