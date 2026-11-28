import { useEffect, useState } from "react";

export interface Device { id: string; label: string }

/**
 * The cameras plugged into this computer. Browsers only reveal their names once the person has
 * allowed the camera, so pass something that changes when that happens (`refresh`) to read again.
 */
export function useDevices(refresh: unknown): Device[] {
  const [cameras, setCameras] = useState<Device[]>([]);
  useEffect(() => {
    if (!navigator.mediaDevices?.enumerateDevices) return;
    let stopped = false;
    const read = async () => {
      const all = await navigator.mediaDevices.enumerateDevices().catch(() => []);
      if (stopped) return;
      setCameras(all.filter((device) => device.kind === "videoinput" && device.deviceId)
        .map((device, i) => ({ id: device.deviceId, label: device.label || `Camera ${i + 1}` })));
    };
    void read();
    navigator.mediaDevices.addEventListener("devicechange", read); // a camera was plugged in or removed
    return () => {
      stopped = true;
      navigator.mediaDevices.removeEventListener("devicechange", read);
    };
  }, [refresh]);
  return cameras;
}
