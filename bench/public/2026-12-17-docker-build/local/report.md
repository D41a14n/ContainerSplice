# bench v3 report: 20261217T053755Z-local

| app | tool | n | median s | IQR | 95% CI of median | failed | uploads/run (min-max) | drift rho |
|---|---|---:|---:|---|---|---:|---|---:|
| dotnet | docker-first | 30 | 6.319 | 6.293-6.370 | 6.297-6.335 | 0 | 3-3 | -0.31 |
| dotnet | ctrsp-first | 30 | 2.731 | 2.724-2.742 | 2.724-2.737 | 0 | 2-2 | -0.03 |
| dotnet | docker-again | 30 | 2.924 | 2.846-2.963 | 2.857-2.952 | 0 | 2-2 | +0.36 |
| dotnet | ctrsp-again | 30 | 0.502 | 0.494-0.508 | 0.497-0.505 | 0 | 2-2 | +0.60 DRIFT |
| java | docker-first | 30 | 9.381 | 9.324-9.489 | 9.333-9.446 | 0 | 3-3 | -0.35 |
| java | ctrsp-first | 30 | 3.608 | 3.584-3.625 | 3.589-3.620 | 0 | 2-2 | +0.07 |
| java | docker-again | 30 | 3.549 | 3.527-3.658 | 3.533-3.579 | 0 | 2-2 | -0.02 |
| java | ctrsp-again | 30 | 0.759 | 0.722-0.821 | 0.728-0.797 | 0 | 2-2 | +0.35 |

| app | pair | docker median / ctrsp median | 95% bootstrap interval |
|---|---|---:|---|
| dotnet | first | 2.31 | 2.31-2.32 |
| dotnet | again | 5.82 | 5.72-5.90 |
| java | first | 2.60 | 2.59-2.62 |
| java | again | 4.68 | 4.47-4.84 |
