// This file resolves Model endpoint identities shared by preview and generation.
package designeval

import "goa.design/model/mdl"

// studioNode is the Model identity and display information needed for a
// binding. Container and external-system nodes can be targets of clients.
type studioNode struct {
	// id is Model's endpoint identity and key is its stable viewer identity.
	id, key string
	// keyDeclared records whether the author wrote Key() explicitly, which
	// distinguishes a declared key from the generated ID used as fallback.
	keyDeclared bool
	// name is the displayed title of the Model element.
	name string
	// service names the Goa owner when this is a service-backed container.
	service string
	// servicePackages contains the Architect's selection when more than one
	// repository package can serve the container.
	servicePackages ProjectServiceSelection
	// systemID is the Model system that owns a container.
	systemID string
	// description and technology are authored container facts.
	description, technology string
	// kind describes a structural container. Visual actors and system groups have no kind.
	kind string
	// relationships lists the edges Model declares on this source element.
	relationships []*mdl.Relationship
}

// ProjectServiceSelection names the repository packages selected by an
// Architect. The resolver accepts only packages linked to the service.
type ProjectServiceSelection struct {
	Implementation string
	Command        string
}

// modelKey uses Model's stable authored key with its own ID as the fallback.
func modelKey(key, id string) string {
	if key != "" {
		return key
	}
	return id
}

// indexModel keeps each Model ID for relationship resolution and records its
// public key for the twin. Display-only elements still resolve as endpoints.
func indexModel(model *mdl.Model) []studioNode {
	var nodes []studioNode
	for _, actor := range model.People {
		nodes = append(nodes, studioNode{
			id: actor.ID, key: modelKey(actor.Key, actor.ID), keyDeclared: actor.Key != "", name: actor.Name,
			description: actor.Description, relationships: actor.Relationships,
		})
	}
	for _, system := range model.Systems {
		key := modelKey(system.Key, system.ID)
		kind := ""
		if system.Location == mdl.LocationExternal {
			kind = "external"
		}
		nodes = append(nodes, studioNode{
			id: system.ID, key: key, keyDeclared: system.Key != "", name: system.Name, kind: kind, description: system.Description, relationships: system.Relationships,
		})
		for _, container := range system.Containers {
			key := modelKey(container.Key, container.ID)
			kind := "store"
			if container.ServiceName != "" {
				kind = "service"
			}
			nodes = append(nodes, studioNode{
				id: container.ID, key: key, keyDeclared: container.Key != "", name: container.Name,
				kind: kind, service: container.ServiceName, systemID: system.ID, description: container.Description,
				technology: container.Technology, relationships: container.Relationships,
				servicePackages: ProjectServiceSelection{
					Implementation: container.Properties["implementationPackage"],
					Command:        container.Properties["commandPackage"],
				},
			})
		}
	}
	return nodes
}
