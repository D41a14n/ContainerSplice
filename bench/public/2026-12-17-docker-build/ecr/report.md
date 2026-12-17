# bench v3 report: 20261217T053755Z-ecr

| app | tool | n | median s | IQR | 95% CI of median | failed | uploads/run (min-max) | drift rho |
|---|---|---:|---:|---|---|---:|---|---:|
| dotnet | docker-first | 30 | 7.089 | 6.977-7.166 | 6.982-7.128 | 0 | n/a | +0.08 |
| dotnet | ctrsp-first | 30 | 4.198 | 4.124-4.301 | 4.125-4.266 | 0 | n/a | -0.48 DRIFT |
| dotnet | docker-again | 30 | 3.555 | 3.531-3.624 | 3.536-3.582 | 0 | n/a | -0.15 |
| dotnet | ctrsp-again | 30 | 1.403 | 1.371-1.443 | 1.379-1.439 | 0 | n/a | -0.35 |
| java | docker-first | 30 | 10.103 | 10.019-10.241 | 10.028-10.188 | 0 | n/a | +0.23 |
| java | ctrsp-first | 30 | 5.285 | 5.241-5.383 | 5.245-5.335 | 0 | n/a | -0.25 |
| java | docker-again | 30 | 4.533 | 4.487-4.637 | 4.492-4.611 | 0 | n/a | +0.17 |
| java | ctrsp-again | 30 | 1.957 | 1.917-1.981 | 1.930-1.976 | 0 | n/a | -0.16 |

| app | pair | docker median / ctrsp median | 95% bootstrap interval |
|---|---|---:|---|
| dotnet | first | 1.69 | 1.65-1.71 |
| dotnet | again | 2.53 | 2.48-2.57 |
| java | first | 1.91 | 1.89-1.93 |
| java | again | 2.32 | 2.29-2.37 |
