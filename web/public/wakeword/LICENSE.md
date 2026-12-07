# Wake-word models: not covered by this repository's MIT licence

`melspectrogram.onnx`, `embedding_model.onnx` and `hey_jarvis_v0.1.onnx` are
openWakeWord's pretrained models (https://github.com/dscripka/openWakeWord,
release v0.5.1), by David Scripka, licensed under Creative Commons
Attribution-NonCommercial-ShareAlike 4.0 (CC BY-NC-SA 4.0,
https://creativecommons.org/licenses/by-nc-sa/4.0/). They are included
unchanged, with this attribution, and are redistributed under that licence
only; the MIT licence of the rest of this repository does not apply to them.

CC BY-NC-SA allows copying and redistributing them for non-commercial
purposes. Any commercial use of Papaya with these files needs either other
models (openWakeWord's training code is Apache-2.0: a model trained by us is
ours) or a commercial wake-word engine. The runtime, onnxruntime-web, is MIT.
