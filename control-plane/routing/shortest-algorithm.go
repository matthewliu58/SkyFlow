package routing

import (
	"container/heap"
	"math"
)

// Priority Queue
type PQNode struct {
	node  string
	cost  float64
	index int
}

type PriorityQueue []*PQNode

func (pq PriorityQueue) Len() int           { return len(pq) }
func (pq PriorityQueue) Less(i, j int) bool { return pq[i].cost < pq[j].cost }
func (pq PriorityQueue) Swap(i, j int) {
	pq[i], pq[j] = pq[j], pq[i]
	pq[i].index, pq[j].index = i, j
}

func (pq *PriorityQueue) Push(x interface{}) {
	n := len(*pq)
	item := x.(*PQNode)
	item.index = n
	*pq = append(*pq, item)
}

func (pq *PriorityQueue) Pop() interface{} {
	old := *pq
	n := len(old)
	item := old[n-1]
	old[n-1] = nil
	item.index = -1
	*pq = old[0 : n-1]
	return item
}

// Dijkstra finds the minimum-weight path over the split-node graph. Edge
// weights already follow the DQC model W_e = w^R·Q_e + V^R·p_e, so no extra
// scaling is applied here (a uniform factor would not change the path anyway).
func (g *GraphManager) Dijkstra(start, end string) ([]string, float64) {

	edges := g.GetEdges()

	// Build graph and node set
	graph := make(map[string][]*Edge)
	nodes := make(map[string]struct{})
	for _, e := range edges {
		graph[e.SourceIp] = append(graph[e.SourceIp], e)
		nodes[e.SourceIp] = struct{}{}
		nodes[e.DestinationIp] = struct{}{}
	}

	// Validate start and end nodes exist
	if _, ok := nodes[start]; !ok {
		return nil, math.Inf(1)
	}
	if _, ok := nodes[end]; !ok {
		return nil, math.Inf(1)
	}

	// Initialize distance map and predecessor node map
	dist := make(map[string]float64)
	prev := make(map[string]string)
	for node := range nodes {
		dist[node] = math.Inf(1)
	}
	dist[start] = 0

	// Initialize priority queue
	pq := &PriorityQueue{}
	heap.Init(pq)
	heap.Push(pq, &PQNode{
		node: start,
		cost: 0,
	})

	// Process priority queue
	for pq.Len() > 0 {
		// Pop node with lowest current cost
		u := heap.Pop(pq).(*PQNode)
		currNode := u.node
		currCost := u.cost

		// [Core Fix] Add validation: if current popped cost > recorded shortest distance, skip this node (better path already processed)
		if currCost > dist[currNode] {
			continue
		}

		// Reached destination, backtrack path and return
		if currNode == end {
			// Backtrack path via prev mapping
			path := []string{}
			for node := end; node != ""; node = prev[node] {
				path = append([]string{node}, path...)
			}
			return path, currCost
		}

		// Iterate adjacent edges of current node, update shortest paths
		for _, e := range graph[currNode] {
			nextNode := e.DestinationIp
			// Calculate new path cost
			newCost := currCost + e.Weight()

			// If new path is better, update distance and push to priority queue
			if newCost < dist[nextNode] {
				dist[nextNode] = newCost
				prev[nextNode] = currNode // Record predecessor node
				heap.Push(pq, &PQNode{
					node: nextNode,
					cost: newCost,
				})
			}
		}
	}

	// Cannot reach destination
	return nil, math.Inf(1)
}
