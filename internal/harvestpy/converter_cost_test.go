package harvestpy

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runConverterProbe runs a Python probe against the embedded converter.py in
// the pinned interpreter: the engines it checks (docling, torch, onnxruntime,
// RapidOCR, pymupdf4llm) live only there.
func runConverterProbe(t *testing.T, probe string, env ...string) string {
	t.Helper()
	python := os.Getenv("HARVESTPY_CORPUS_PYTHON")
	if python == "" {
		t.Skip("HARVESTPY_CORPUS_PYTHON is not set; the engines live only in the pinned interpreter")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "converter.py"), ConverterSource(), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, "-c", probe, dir)
	cmd.Env = append(append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1"), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("probe failed: %v\n%s", err, out)
	}
	return string(out)
}

// Every compute engine a worker loads runs at most 4 threads, fewer when the
// inherited environment asks fewer, and onnxruntime's threads never spin idle.
func TestConverterEnginesRunAtMostFourThreads(t *testing.T) {
	const probe = `
import os, pathlib, sys, tempfile
sys.path.insert(0, sys.argv[1])
import onnxruntime
built = []  # (label, the options each onnxruntime session was built with)
construct = onnxruntime.InferenceSession.__init__
def observed(self, path_or_bytes, *args, **kwargs):
    construct(self, path_or_bytes, *args, **kwargs)
    built.append((pathlib.Path(str(path_or_bytes)).name, self.get_session_options()))
onnxruntime.InferenceSession.__init__ = observed
import converter as c
rows = [('ENGINE_THREADS', c.ENGINE_THREADS, 4)]
# inherited 16, unset, and 2: capped at 4, set to 4, kept at 2
rows += [(name, os.environ[name], want) for name, want in
         (('OMP_NUM_THREADS', '4'), ('OPENBLAS_NUM_THREADS', '4'), ('VECLIB_MAXIMUM_THREADS', '2'))]
import torch
rows.append(('torch.get_num_threads', torch.get_num_threads(), 4))
from docling.datamodel.accelerator_options import AcceleratorOptions
from docling.datamodel.base_models import InputFormat
rows.append(('docling default num_threads', AcceleratorOptions().num_threads, 4))
for script in ('latin', 'he'):
    converter = c._docling_ocr_converter(script, pathlib.Path('/no-models'), None)
    options = converter.format_to_options[InputFormat.PDF].pipeline_options
    rows.append(('OCR num_threads ' + script, options.accelerator_options.num_threads, 4))
import pymupdf
page_pdf = pathlib.Path(tempfile.mkdtemp()) / 'page.pdf'
with pymupdf.open() as document:
    document.new_page().insert_text((72, 90), 'One page for the layout model.', fontsize=11)
    document.save(str(page_pdf))
c._pymupdf4llm_markdown(page_pdf, True, [0])  # the layout renderer loads its onnxruntime models
layout_sessions = len(built)
rows.append(('layout model sessions built', layout_sessions > 0, True))
# A session built the way RapidOCR builds its own: its builder's options, no thread count asked.
from omegaconf import OmegaConf
from rapidocr.inference_engine.onnxruntime.main import OrtInferSession
model = next(pathlib.Path(pymupdf.layout.__file__).parent.rglob('*.onnx'))
onnxruntime.InferenceSession(str(model), sess_options=OrtInferSession._init_sess_opts(OmegaConf.create(
    {'intra_op_num_threads': -1, 'inter_op_num_threads': -1, 'enable_cpu_mem_arena': False})),
    providers=['CPUExecutionProvider'])
rows.append(('RapidOCR-built session', len(built), layout_sessions + 1))
for name, options in built:
    rows.append(('onnxruntime intra_op_num_threads ' + name, options.intra_op_num_threads, 4))
    for pool in ('intra_op', 'inter_op'):
        try:
            spinning = options.get_session_config_entry('session.%s.allow_spinning' % pool)
        except RuntimeError as exc:  # an entry never set: spinning stays on
            spinning = 'unset (%s)' % exc
        rows.append(('onnxruntime %s spinning %s' % (pool, name), spinning, '0'))
bad = [(name, got, want) for name, got, want in rows if got != want]
assert not bad, 'name, got, want: %r' % bad
print('engine thread rows passed: %d onnxruntime sessions: %d' % (len(rows), len(built)))
`
	out := runConverterProbe(t, probe, "OMP_NUM_THREADS=16", "OPENBLAS_NUM_THREADS=", "VECLIB_MAXIMUM_THREADS=2")
	// The layout model loads two sessions (its feature extractor and its
	// classifier), RapidOCR's one more; each adds three rows.
	if want := "engine thread rows passed: 19 onnxruntime sessions: 3\n"; !strings.HasSuffix(out, want) {
		t.Fatalf("probe output = %q, want it to end %q", out, want)
	}
}

// The legacy PDF renderer's font-size header table is read once per document,
// not once per page: each to_markdown call read every page's spans for it, so
// a page-by-page conversion paid pages squared span extractions.
func TestPDFHeaderTableIsReadOncePerDocument(t *testing.T) {
	const probe = `
import pathlib, sys, tempfile
sys.path.insert(0, sys.argv[1])
import converter as c
import pymupdf
from pymupdf4llm.helpers import pymupdf_rag
reads = []
identify = pymupdf_rag.IdentifyHeaders
class Counted(identify):
    def __init__(self, *args, **kwargs):
        reads.append(1)
        super().__init__(*args, **kwargs)
pymupdf_rag.IdentifyHeaders = Counted
path = pathlib.Path(tempfile.mkdtemp()) / 'three.pdf'
with pymupdf.open() as document:
    for number in (1, 2, 3):
        page = document.new_page()
        page.insert_text((72, 90), 'Chapter %d' % number, fontsize=22)
        for line in range(12):
            page.insert_text((72, 130 + 14 * line), 'Body line %d of page %d.' % (line, number), fontsize=11)
    document.save(str(path))
markdown = c.convert_pdf(path, {})
print('header reads: %d' % len(reads))
print(markdown)
`
	out := runConverterProbe(t, probe)
	want := "header reads: 1\n" + chapter(1) + "\n\n\n\n\n" + chapter(2) + "\n\n\n\n\n" + chapter(3) + "\n\n\n\n"
	if out != want {
		t.Fatalf("probe output =\n%q\nwant\n%q", out, want)
	}
}

// chapter is one probe page's Markdown: its heading, then its 12 body lines.
func chapter(page int) string {
	lines := []string{fmt.Sprintf("# Chapter %d\n", page)}
	for line := 0; line < 12; line++ {
		lines = append(lines, fmt.Sprintf("Body line %d of page %d.", line, page))
	}
	return strings.Join(lines, "\n")
}
