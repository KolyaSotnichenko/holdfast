package com.github.kolyasotnichenko.holdfast;

import android.app.job.JobParameters;
import android.app.job.JobService;
import android.util.Log;

/** Android викликає його, коли телефон заряджається в мережі без обліку трафіку (GUI-12). */
public final class CopiesService extends JobService {
  private Process running;
  private int job;

  @Override public boolean onStartJob(JobParameters params) {
    Copies copies = new Copies(this);
    Process p;
    try {
      p = copies.start();
    } catch (Exception e) {
      Log.e("holdfast-copies", "cannot start", e);
      return false;
    }
    if (p == null) return false;
    running = p;
    job = params.getJobId();
    new Thread(() -> {
      try {
        copies.follow(p);
      } catch (Exception e) {
        Log.e("holdfast-copies", "stopped", e);
      }
      jobFinished(params, false);
    }).start();
    return true;
  }

  @Override public boolean onStopJob(JobParameters params) {
    if (running != null && job == params.getJobId()) new Copies(this).stop();
    return true; // продовжити, щойно умови знову виконано
  }
}
