//go:build !android && ((linux && (amd64 || arm64 || loong64)) || js)

package gl

func initProgramCache(*Renderer) {}

func linkProgramCached(_ *Renderer, vertex, fragment string) (uint32, error) {
	return link(vertex, fragment)
}
