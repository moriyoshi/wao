module github.com/moriyoshi/wao

go 1.27

require (
	github.com/moriyoshi/nyanjit v0.0.0
	github.com/moriyoshi/nyanjit/backend v0.0.0
	github.com/moriyoshi/wao/rt v0.0.0
)

require (
	github.com/ebitengine/purego v0.12.0-alpha.2 // indirect
	golang.org/x/sys v0.31.0 // indirect
)

replace (
	github.com/moriyoshi/nyanjit => ../nyanjit
	github.com/moriyoshi/nyanjit/backend => ../nyanjit/backend
	github.com/moriyoshi/wao/rt => ./rt
)
