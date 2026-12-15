// This file renders a first test module for a project that already has a system.
package scaffold

// AdoptedSuite renders the starter test module without the native readiness
// example. Story refresh resolves its dependencies against the authored design.
func AdoptedSuite(modulePath, highbayVersion, projectSums string) (map[string]string, error) {
	d, err := newData(Options{Module: modulePath, HighbayVersion: highbayVersion})
	if err != nil {
		return nil, err
	}
	d.Adopted = true
	files := map[string]string{SuiteDir + "/go.sum": projectSums}
	err = visitTemplates(blankTemplates+"/eval", d, func(name string, content []byte) error {
		files[SuiteDir+"/"+name] = string(content)
		return nil
	}, func(string) bool { return true })
	return files, err
}
