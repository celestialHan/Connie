if (process.env.CONNIE_TEST_LOOPBACK !== '1') {
  console.error('BLOCKED: HTTP L1 requires explicit loopback permission (CONNIE_TEST_LOOPBACK=1).');
} else {
  console.error('BLOCKED: the two-process HTTP L1 harness is unimplemented.');
}
process.exitCode = 1;
