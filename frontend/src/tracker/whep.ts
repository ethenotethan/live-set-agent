// Playing a network camera in the browser. A camera on a home network speaks RTSP, which browsers
// cannot play. A small bridge program on the same network (go2rtc) turns it into WebRTC, and this is
// the browser's half of that conversation: the standard WHEP handshake, one request and one answer.

export interface Feed { stream: MediaStream; close: () => void }

/** Connect to a WHEP address and return the camera's picture as a stream, ready for a video element. */
export async function connectCamera(address: string): Promise<Feed> {
  const peer = new RTCPeerConnection();
  const stream = new MediaStream();
  peer.addTransceiver("video", { direction: "recvonly" });
  const picture = new Promise<void>((resolve, reject) => {
    peer.ontrack = (event) => { stream.addTrack(event.track); resolve(); };
    peer.onconnectionstatechange = () => { if (peer.connectionState === "failed") reject(new Error("the connection to the camera failed")); };
    window.setTimeout(() => reject(new Error("the camera did not send a picture within 15 seconds")), 15_000);
  });
  try {
    await peer.setLocalDescription(await peer.createOffer());
    // The bridge takes one message, so wait until this browser has listed every route it can be reached by.
    await new Promise<void>((resolve) => {
      if (peer.iceGatheringState === "complete") return resolve();
      peer.onicegatheringstatechange = () => { if (peer.iceGatheringState === "complete") resolve(); };
      window.setTimeout(resolve, 2500);
    });
    let response: Response;
    try {
      response = await fetch(address, { method: "POST", headers: { "Content-Type": "application/sdp" }, body: peer.localDescription!.sdp });
    } catch {
      throw new Error("nothing answered at that address. Check the camera bridge is running and that this browser may reach it");
    }
    if (!response.ok) throw new Error(`the camera bridge answered ${response.status}${response.status === 404 ? ": it has no stream by that name" : ""}`);
    await peer.setRemoteDescription({ type: "answer", sdp: await response.text() });
    await picture;
    return { stream, close: () => peer.close() };
  } catch (problem) {
    peer.close();
    throw problem;
  }
}
