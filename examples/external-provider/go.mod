module example.com/file-provider

go 1.27.2

require github.com/ungarscool1/goblins v0.0.0

// In a repository of your own, require a released version and drop this line.
replace github.com/ungarscool1/goblins => ../..
