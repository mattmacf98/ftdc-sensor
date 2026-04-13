package ftdcsensor

type TrieNode struct {
	children map[string]*TrieNode
	key      string
	value    interface{}
	isLeaf   bool
}

type Trie struct {
	root *TrieNode
}

func NewTrie() *Trie {
	return &Trie{
		root: &TrieNode{
			children: make(map[string]*TrieNode),
		},
	}
}

func (t *Trie) Insert(parts []string, value interface{}) {
	node := t.root
	for _, part := range parts {
		if node.children[part] == nil {
			node.children[part] = &TrieNode{
				children: make(map[string]*TrieNode),
			}
		}
		node = node.children[part]
		node.key = part
	}
	node.isLeaf = true
	node.value = value
}

func (t *Trie) ToJson() map[string]interface{} {
	jsonMap := make(map[string]interface{})
	for key, child := range t.root.children {
		jsonMap[key] = child.ToJson()
	}

	return jsonMap
}

func (n *TrieNode) ToJson() any {
	if n.isLeaf {
		return n.value
	}

	jsonMap := make(map[string]interface{})
	if len(n.children) > 0 {
		for key, child := range n.children {
			jsonMap[key] = child.ToJson()
		}
	}

	return jsonMap
}
