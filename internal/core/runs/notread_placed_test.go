package runs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// By the tester of "not read": an asset with a place that does not say whether it is in the unread part.

// The pool lists the container lxc/5, whose node nobody told. That no container was seen in a node yet doesn't say that nodes hold none.
func TestPlaced_AContainerKnownOnlyFromItsPool(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "pool/p", "node/a", "node/b", "vm/1", "lxc/5"},
		[2]string{"cluster/c", "node/a"}, [2]string{"cluster/c", "node/b"}, [2]string{"cluster/c", "pool/p"}, [2]string{"node/a", "vm/1"}, [2]string{"pool/p", "lxc/5"}))
	s := func() sent {
		return things([]string{"cluster/c", "pool/p", "node/a", "vm/1"}, [2]string{"cluster/c", "node/a"}, [2]string{"cluster/c", "pool/p"}, [2]string{"node/a", "vm/1"})
	}
	e.ok(t, s(), NotReadInput{Under: at("node/b"), Reason: "The node b is off."})
	assert.True(t, e.has(t, at("lxc/5")), "it may be on the node that is off")
	e.ok(t, s())
	assert.False(t, e.has(t, at("lxc/5")))
}

// A filter left out namespace b, so its service hung from the cluster. The filter is lifted while b can't be read.
func TestPlaced_AServiceThatHungFromTheClusterWhileItsNamespaceWasFiltered(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "ns/a", "pod/1", "service/2"}, [2]string{"cluster/c", "ns/a"}, [2]string{"ns/a", "pod/1"}, [2]string{"cluster/c", "service/2"}))
	e.ok(t, things([]string{"cluster/c", "ns/a", "pod/1"}, [2]string{"cluster/c", "ns/a"}, [2]string{"ns/a", "pod/1"}), nsB)
	assert.True(t, e.has(t, at("service/2")), "it may be in b")
}

// The same with a pod, a type that namespaces were seen to hold.
func TestPlaced_APodThatHungFromTheClusterWhileItsNamespaceWasFiltered(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "ns/a", "pod/1", "pod/2"}, [2]string{"cluster/c", "ns/a"}, [2]string{"ns/a", "pod/1"}, [2]string{"cluster/c", "pod/2"}))
	e.ok(t, things([]string{"cluster/c", "ns/a", "pod/1"}, [2]string{"cluster/c", "ns/a"}, [2]string{"ns/a", "pod/1"}), nsB)
	assert.True(t, e.has(t, at("pod/2")))
}

// A new folder is first seen while no file can be read, and can't be read itself next.
func TestPlaced_ANewFolderInsideAFolderSeenWhileFilesWereUnread(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	in := [2]string{"folder/outer", "folder/sub"}
	e.ok(t, things([]string{"folder/outer", "file/1"}, [2]string{"folder/outer", "file/1"}))
	e.ok(t, things([]string{"folder/outer", "folder/sub"}, in), NotReadInput{Type: "file", Reason: "Files can't be read."})
	require.True(t, e.has(t, at("file/1")))
	e.ok(t, things([]string{"folder/outer", "folder/sub"}, in), NotReadInput{Under: at("folder/sub"), Reason: "The folder sub can't be read."})
	assert.True(t, e.has(t, at("file/1")), "no run has read sub")
}
