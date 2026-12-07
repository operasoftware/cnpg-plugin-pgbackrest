/*
Copyright The CloudNativePG Contributors
Copyright 2025, Opera Norway AS

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package testutil provides helpers shared by the pgBackRest command tests.
package testutil

import "strings"

// CountOption returns how many times the option name is present in argv,
// counting both the "--name value" and the "--name=value" spellings.
func CountOption(argv []string, name string) int {
	count := 0
	for _, arg := range argv {
		if arg == name || strings.HasPrefix(arg, name+"=") {
			count++
		}
	}
	return count
}
