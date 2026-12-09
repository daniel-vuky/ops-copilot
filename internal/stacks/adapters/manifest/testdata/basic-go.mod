// A hand-written go.mod for the parser tests.
module example.test/app

go 1.24

toolchain go1.24.3

godebug default=go1.21

godebug (
	panicnil=1
	asynctimerchan=0
)

require example.test/single v1.0.0

require (
	example.test/direct v1.2.3
	example.test/indirect v0.4.0 // indirect
	"example.test/quoted" v2.0.0+incompatible
	`example.test/raw` v0.0.0-20240101000000-0123456789ab
	example.test/replaced v1.0.0
	example.test/replaced-any v1.5.0
	example.test/local v0.1.0
	example.test/other-version v1.1.0
)

replace example.test/replaced v1.0.0 => example.test/fork v1.2.0

replace example.test/other-version v1.0.0 => example.test/never v9.9.9

replace (
	example.test/replaced-any => example.test/fork-any v2.0.0
	example.test/local => ../local
)

tool example.test/tool/cmd

tool (
	example.test/tool/a
	example.test/tool/b
)

exclude example.test/excluded v1.0.0

exclude (
	example.test/excluded v1.1.0
)

retract v0.9.0

retract (
	v0.8.0 // a broken release
	[v0.1.0, v0.2.0]
)

ignore ./node_modules

ignore (
	./third_party
	./web
)
