package dispatching

import (
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

// firstXCD rotates only at the physical link boundary. The CP still
// counts both submissions and completions by logical stripe.
func (d *DispatcherImpl) firstXCD(younger int) int {
	if d.queueStartXCD == 0 {
		return 0
	}
	n := len(d.hws)
	return (d.queueStartXCD + n - younger%n) % n
}

// Every active XCD owns a disjoint subset. A stalled link does not block its peers.
func (d *DispatcherImpl) submitPartitions() bool {
	s := d.state()
	if !d.alg.HasNext() {
		return false
	}
	launch := s.Dispatching.Payload.(protocol.LaunchKernelReq)
	progress := false
	first := d.firstXCD(launch.YoungerQueues)
	for i := range d.xcdPorts {
		die := (first + i) % len(d.xcdPorts)
		port := d.xcdPorts[die]
		p := &s.Algorithm.Partitions[i]
		if p.Count == p.Dispatched || !port.CanSend() {
			continue
		}
		startup := xcdStart{}
		if len(s.XCDStarts) > 0 {
			startup = s.XCDStarts[i]
		}
		req := messaging.Msg{ID: d.cp.NewID(), Src: port.AsRemote(), Dst: d.hws[die],
			Payload: protocol.XCDLaunch{Startup: startup.Mode, NotBefore: startup.NotBefore,
				QueueID: launch.QueueID, PID: launch.PID,
				FirstXCD: first, LaunchID: launch.LaunchID, Grid: p.Grid, Preload: launch.Preload}}
		s.WgTaskIDs[req.ID] = d.cp.TaskTracker().StartReqOut(d, req, s.LaunchTaskID)
		s.XCDRequests[i] = req.ID
		port.Send(req)
		p.Dispatched = p.Count
		s.Algorithm.Dispatched += p.Count
		s.NumDispatchedWGs += p.Count
		if d.progressBar != nil {
			d.progressBar.IncrementInProgress(uint64(p.Count))
		}
		progress = true
	}
	return progress
}

func (d *DispatcherImpl) finishPartition(msg messaging.Msg) bool {
	s := d.state()
	for i, id := range s.XCDRequests {
		if id == 0 || id != msg.RspTo {
			continue
		}
		done := msg.Payload.(protocol.XCDDone)
		if len(s.XCDStarts) > 0 {
			launch := s.Dispatching.Payload.(protocol.LaunchKernelReq)
			die := (d.firstXCD(launch.YoungerQueues) + i) % len(d.hws)
			d.history().retire(die, done.Last)
		}
		if s.NumCompletedWGs == 0 || done.First < s.WavesFrom {
			s.WavesFrom = done.First
		}
		s.WavesDone = max(s.WavesDone, done.Last)
		n := s.Algorithm.Partitions[i].Count
		s.NumCompletedWGs += n
		s.XCDRequests[i] = 0
		d.cp.TaskTracker().EndReqOut(s.WgTaskIDs[id])
		delete(s.WgTaskIDs, id)
		if d.progressBar != nil {
			d.progressBar.MoveInProgressToFinished(uint64(n))
		}
		if s.NumCompletedWGs == d.alg.NumWG() {
			s.CompletionLeft = d.completionCycles()
		}
		return true
	}
	return false
}
