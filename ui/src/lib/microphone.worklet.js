// Gives the sound of the microphone to the page in pieces of about 10 ms (microphone.ts). It is a plain file of its own,
// because the page may load scripts only from its own address.
class Microphone extends AudioWorkletProcessor {
  constructor() {
    super()
    this.at = 0
    this.size = Math.max(1, Math.round(sampleRate / 100 / 128)) * 128
    this.piece = new Float32Array(this.size)
  }

  process([[samples]]) {
    // A source without a channel is silent.
    if (samples) this.piece.set(samples, this.at)
    this.at += 128
    if (this.at === this.size) {
      this.port.postMessage(this.piece, [this.piece.buffer]) // the page has it now
      this.piece = new Float32Array(this.size)
      this.at = 0
    }
    return true
  }
}

registerProcessor('knoll-microphone', Microphone)
